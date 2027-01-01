package telegram

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/deliverables"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/textutil"
)

// /files lists the files of a task or a project as buttons, and a tap sends
// one (GitHub #240; telegram-task-control-cluster design, "Amendment
// 2026-12-25 (#240)"). No model takes part.

const (
	maxFileButtons   = 10
	maxProjectTasks  = 30 // the newest tasks a project's list looks at
	maxTaskTree      = 32 // a task and the tasks below it, as findActiveDescendant
	maxFileNameRunes = 40 // of a name on a button
	// maxTelegramUpload is what the Bot API takes in one file.
	maxTelegramUpload = 50 << 20
	fileSendBudget    = 2 * time.Minute
)

const (
	filesPrivateOnly = "I send files only in a private chat with me, because everybody in this chat would see them."
	filesUnavailable = "Could not read the files right now. Try again in a moment."
	fileGone         = "This file is not there any more, or you may not read it."
)

// fileList collects what a person gets of one or more tasks.
type fileList struct {
	files []*persistence.Artifact
	tree  deliverables.Tree
	seen  map[string]bool
}

// add takes a task's results: output files, no step transcripts, and of each
// name the newest. A file that a parent took over from its child shows once.
func (l *fileList) add(ctx context.Context, b *Bot, taskID string) error {
	// Without the bot's logger: looking at a list is no failed delivery.
	sel, err := deliverables.Selector{Tasks: b.taskRepo, Runs: b.execRepo, Files: b.artifactRepo}.ForTask(ctx, taskID, 0)
	if err != nil {
		return err
	}
	l.tree.Add(taskID, sel)
	for _, a := range sel.Files {
		if !isResultFile(a) {
			continue
		}
		name := personFileName(a)
		keys := []string{taskID + "\x00" + name}
		if a.ContentHashSHA256 != nil && *a.ContentHashSHA256 != "" {
			keys = append(keys, name+"\x00"+*a.ContentHashSHA256)
		}
		known := false
		for _, k := range keys {
			known = known || l.seen[k]
			l.seen[k] = true
		}
		if !known {
			l.files = append(l.files, a)
		}
	}
	return nil
}

// isResultFile is the rule for a button and again for its tap.
func isResultFile(a *persistence.Artifact) bool {
	return a != nil && a.ArtifactClass == persistence.ArtifactClassOutput && !executor.IsTranscriptArtifact(a.Name)
}

// personFileName is the name the agent gave the file, on one line.
func personFileName(a *persistence.Artifact) string {
	return strings.Join(strings.Fields(executor.OriginalArtifactName(filepath.Base(a.Name))), " ")
}

func (b *Bot) handleFilesCmd(ctx context.Context, chatID, userID int64, parts []string) error {
	text, files := b.listFiles(ctx, chatID, userID, parts)
	if len(files) == 0 {
		return b.sendMessage(ctx, chatID, text)
	}
	var rows [][]conversation.MessageButton
	for _, a := range files {
		data, err := EncodeCallback("file", "get", a.ID)
		if err != nil {
			b.logger.Error().Err(err).Msg("/files: a file has no button")
			continue
		}
		label := textutil.TruncateRunes(personFileName(a), maxFileNameRunes) + " · " + a.CreatedAt.Local().Format("2 Jan")
		if a.SizeBytes != nil {
			label += " · " + fileSize(*a.SizeBytes)
		}
		rows = append(rows, []conversation.MessageButton{{Label: label, CallbackData: data}})
	}
	markup := inlineMarkupFromButtons(rows)
	return b.sendMessageWithMarkup(ctx, chatID, text, &markup)
}

// listFiles answers /files [project or task-id].
func (b *Bot) listFiles(ctx context.Context, chatID, userID int64, parts []string) (string, []*persistence.Artifact) {
	if chatID != userID {
		return filesPrivateOnly, nil
	}
	if b.taskRepo == nil || b.artifactRepo == nil {
		return "Files are not available on this installation.", nil
	}
	project := b.getActiveProject(chatID)
	if len(parts) > 1 {
		project = parts[1]
		if b.registry == nil || b.registry.GetProject(project) == nil {
			task, msg := b.loadScopedTask(ctx, userID, parts, "")
			if task == nil {
				return msg, nil
			}
			return b.taskFileList(ctx, task)
		}
	}
	if project == "" {
		return "Which files? Send /files with a project or a task id, or choose a project first with /project. /tasks lists the tasks.", nil
	}
	if !b.UserCanAccessProject(userID, project) {
		return fmt.Sprintf("You are not authorized for project '%s'.", project), nil
	}
	return b.projectFileList(ctx, project)
}

func (b *Bot) taskFileList(ctx context.Context, task *persistence.Task) (string, []*persistence.Artifact) {
	list := fileList{seen: map[string]bool{}}
	queue := []string{task.ID}
	visited := map[string]bool{task.ID: true}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		err := list.add(ctx, b, id)
		var children []*persistence.Task
		if err == nil {
			children, err = b.taskRepo.GetChildren(ctx, id)
		}
		if err != nil {
			b.logger.Error().Err(err).Str("task_id", id).Msg("/files: a task's files could not be read")
			return filesUnavailable, nil
		}
		for _, c := range children {
			if c != nil && !visited[c.ID] && len(visited) < maxTaskTree {
				visited[c.ID] = true
				queue = append(queue, c.ID)
			}
		}
	}
	text := "This task has no files yet."
	if task.Status.IsTerminal() {
		text = "This task made no files."
	}
	shown := list.files
	if len(shown) > 0 {
		text = "Files of this task. Tap one to get it."
	}
	if len(shown) > maxFileButtons {
		shown = shown[:maxFileButtons]
		text += fmt.Sprintf("\n%d of %d are shown; all are on the task's page%s.", len(shown), len(list.files), b.consoleLink("/ui/tasks/"+task.ID))
	}
	// Until the task ends, a file that is not there is not missing.
	if note := list.tree.Note(); note != "" && task.Status.IsTerminal() {
		text += "\n" + note
	}
	return text, shown
}

func (b *Bot) projectFileList(ctx context.Context, project string) (string, []*persistence.Artifact) {
	tasks, err := b.taskRepo.List(ctx, persistence.TaskFilter{ProjectID: &project, PageSize: maxProjectTasks})
	list := fileList{seen: map[string]bool{}}
	for i := 0; err == nil && i < len(tasks) && len(list.files) <= maxFileButtons; i++ {
		err = list.add(ctx, b, tasks[i].ID)
	}
	if err != nil {
		b.logger.Error().Err(err).Str("project_id", project).Msg("/files: a project's files could not be read")
		return filesUnavailable, nil
	}
	older := "Send /files with a task id for the files of an older task; /tasks lists the tasks."
	if len(list.files) == 0 {
		return fmt.Sprintf("The last %d tasks of project '%s' made no files. %s", len(tasks), project, older), nil
	}
	text := fmt.Sprintf("Files of project '%s', from its newest tasks. Tap one to get it.", project)
	shown := list.files
	if len(shown) > maxFileButtons || len(tasks) == maxProjectTasks {
		shown = shown[:min(len(shown), maxFileButtons)]
		text += "\n" + older
	}
	return text, shown
}

// consoleLink is ": <address>" of a console page, or "" when the console's
// public address is not configured.
func (b *Bot) consoleLink(path string) string {
	if base := strings.TrimRight(b.config.WebUIBaseURL, "/"); base != "" {
		return ": " + base + path
	}
	return ""
}

func fileSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d B", n)
}

// handleFileCallback sends the file of a tapped button. The rights are checked
// again: a button outlives them.
func (b *Bot) handleFileCallback(ctx context.Context, chatID, userID int64, callbackID, action, artifactID string) error {
	if action != "get" || b.artifactRepo == nil {
		return b.answerCallbackQuery(ctx, callbackID, fileGone, true)
	}
	if chatID != userID {
		return b.answerCallbackQuery(ctx, callbackID, filesPrivateOnly, true)
	}
	a, err := b.artifactRepo.Get(ctx, artifactID)
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		b.logger.Error().Err(err).Str("artifact_id", artifactID).Msg("telegram: a file's record could not be read")
		return b.answerCallbackQuery(ctx, callbackID, filesUnavailable, true)
	}
	if err != nil || !isResultFile(a) || !b.UserCanAccessProject(userID, a.ProjectID) {
		return b.answerCallbackQuery(ctx, callbackID, fileGone, true)
	}
	_ = b.answerCallbackQuery(ctx, callbackID, "The file is on its way.", false)
	go b.deliverFile(context.WithoutCancel(ctx), chatID, a)
	return nil
}

// deliverFile sends one file, apart from the loop that reads the updates. One
// at a time, because a file is held in memory while it is sent.
func (b *Bot) deliverFile(ctx context.Context, chatID int64, a *persistence.Artifact) {
	b.fileSend.Lock()
	defer b.fileSend.Unlock()
	ctx, cancel := context.WithTimeout(ctx, fileSendBudget)
	defer cancel()

	name := personFileName(a)
	place := "It is on its task's page in the console" + b.consoleLink("/ui/artifacts/"+a.ID) + "."
	err := errFileTooBig
	if a.SizeBytes == nil || *a.SizeBytes <= maxTelegramUpload {
		err = errors.New("the send panicked")
		b.survive("/files", func() {
			data, failed := b.readFile(ctx, a)
			if failed == nil {
				failed = b.SendDocumentReader(ctx, chatID, bytes.NewReader(data), name, name)
			}
			err = failed
		})
	}
	log := b.logger.Info()
	var problem string
	switch {
	case errors.Is(err, errFileTooBig):
		problem = fmt.Sprintf("%s is too big for Telegram, which takes up to %s from me. %s", name, fileSize(maxTelegramUpload), place)
	case err != nil:
		log = b.logger.Error().Err(err)
		problem = fmt.Sprintf("I could not send %s. %s", name, place)
	}
	log.Str("artifact_id", a.ID).Str("project_id", a.ProjectID).Int64("chat_id", chatID).Bool("sent", err == nil).
		Msg("telegram: a person asked for a file")
	if problem != "" {
		_ = b.sendMessage(context.WithoutCancel(ctx), chatID, problem)
	}
}

var errFileTooBig = errors.New("the file is too big for Telegram")

// readFile reads a stored file. Its size is checked again, because an old
// record can lack one; the artifact store writes it for every file it takes.
func (b *Bot) readFile(ctx context.Context, a *persistence.Artifact) ([]byte, error) {
	var data []byte
	var err error
	if b.artifactStore != nil {
		data, err = b.artifactStore.Retrieve(ctx, a.ID)
	} else {
		data, err = os.ReadFile(a.StoragePath)
	}
	if err == nil && len(data) > maxTelegramUpload {
		err = errFileTooBig
	}
	return data, err
}
