//go:build e2e_http || e2e_ui

// Command fakepodman stands in for podman on a test daemon's PATH (testing
// design 19, section 18.2; GitHub #1381). `run` starts the real agent program
// (images/vornik-agent/entrypoint.sh) as an ordinary process with the
// container's folders mapped to the mounted ones; the other verbs answer what
// the daemon's runtime manager asks. It isolates nothing: the image, the
// limits, the network policy and the mounts are the podman lane's to test.
//
// Its state is beside the program, because the daemon passes no test variable
// on: containers/<id>/ holds container.json, log and exit, and logs/ the logs
// of the removed ones.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// settings is what testbed writes beside this program.
type settings struct {
	Entrypoint string `json:"entrypoint"` // the agent program
	Tools      string `json:"tools"`      // the folder with its helper programs
	// ProjectInPlace leaves the project's folder where it is, as a mount does,
	// and puts a link to it into the workspace. The agent's file tools refuse
	// such a link; its shell does not.
	ProjectInPlace bool `json:"projectInPlace"`
}

type container struct {
	ID, Name, Image string
	Labels, Env     map[string]string
	Mounts          map[string]string // path in the container -> path here
	PID             int               // the agent's process group; 0 before it starts
}

var home string

func main() {
	exe, err := os.Executable()
	if err != nil {
		fail(125, err.Error())
	}
	home = filepath.Dir(exe)
	args := os.Args[1:]
	if len(args) == 0 {
		fail(125, "no verb")
	}
	switch verb, rest := args[0], args[1:]; verb {
	case "version":
		fmt.Println(`{"Client":{"Version":"5.0.0"},"Server":{"Version":"5.0.0"}}`)
	case "image":
		image(rest)
	case "pull":
	case "run":
		run(rest)
	case "agent": // this program's own second half, started by run
		agent(rest[0])
	case "wait":
		wait(find(last(rest)))
	case "stop":
		stop(find(last(rest)))
	case "rm":
		c := find(last(rest))
		stop(c)
		// The log outlives the container: it is what a failed test shows.
		_ = os.MkdirAll(filepath.Join(home, "logs"), 0o700)
		_ = os.Rename(filepath.Join(c.dir(), "log"), filepath.Join(home, "logs", c.Name+"-"+c.ID[:8]+".log"))
		_ = os.RemoveAll(c.dir())
	case "inspect":
		inspect(find(last(rest)))
	case "logs":
		logs(rest)
	case "ps":
		ps(rest)
	case "stop-all": // testbed's own, when the daemon is gone
		for _, c := range all() {
			stop(c)
		}
	default:
		fail(125, "the stand-in podman has no "+verb)
	}
}

func fail(code int, msg string) {
	fmt.Fprintln(os.Stderr, "Error: "+msg)
	os.Exit(code)
}

func last(a []string) string {
	if len(a) == 0 {
		fail(125, "no container named")
	}
	return a[len(a)-1]
}

func (c *container) dir() string { return filepath.Join(home, "containers", c.ID) }

func (c *container) save() {
	b, _ := json.Marshal(c)
	tmp := filepath.Join(c.dir(), ".container.json")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		fail(125, err.Error())
	}
	_ = os.Rename(tmp, filepath.Join(c.dir(), "container.json"))
}

func load(id string) (*container, error) {
	b, err := os.ReadFile(filepath.Join(home, "containers", id, "container.json"))
	if err != nil {
		return nil, err
	}
	c := &container{}
	return c, json.Unmarshal(b, c)
}

func all() (out []*container) {
	entries, _ := os.ReadDir(filepath.Join(home, "containers"))
	for _, e := range entries {
		if c, err := load(e.Name()); err == nil {
			out = append(out, c)
		}
	}
	return out
}

func find(ref string) *container {
	for _, c := range all() {
		if c.ID == ref || c.Name == ref {
			return c
		}
	}
	fail(1, fmt.Sprintf("no such container %q", ref))
	return nil
}

// exitCode is the container's exit code, once it has ended.
func (c *container) exitCode() (int, bool) {
	b, err := os.ReadFile(filepath.Join(c.dir(), "exit"))
	if err != nil {
		// Removed while somebody waits for it: a wait of a killed daemon stayed
		// behind for hours (#1381).
		_, gone := os.Stat(c.dir())
		return 137, os.IsNotExist(gone)
	}
	n, err := strconv.Atoi(string(b))
	return n, err == nil
}

// boolFlags are the flags of `podman run` that take no value here.
var boolFlags = map[string]bool{"--detach": true, "--replace": true, "--read-only": true}

func run(args []string) {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	c := &container{ID: hex.EncodeToString(raw), Labels: map[string]string{}, Env: map[string]string{}, Mounts: map[string]string{}}
	i := 0
	for ; i < len(args) && strings.HasPrefix(args[i], "-"); i++ {
		if boolFlags[args[i]] || strings.Contains(args[i], "=") {
			continue
		}
		flag := args[i]
		i++
		k, v, _ := strings.Cut(args[i], "=")
		switch flag {
		case "--name":
			c.Name = args[i]
		case "--label":
			c.Labels[k] = v
		case "--env":
			c.Env[k] = v
		case "--volume":
			if p := strings.Split(args[i], ":"); len(p) >= 2 {
				c.Mounts[p[1]] = p[0]
			}
		}
	}
	if i >= len(args) {
		fail(125, "no image")
	}
	c.Image = args[i]
	if err := os.MkdirAll(c.dir(), 0o700); err != nil {
		fail(125, err.Error())
	}
	c.save()
	log, err := os.Create(filepath.Join(c.dir(), "log"))
	if err != nil {
		fail(125, err.Error())
	}
	cmd := exec.Command(filepath.Join(home, "podman"), "agent", c.ID)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		fail(125, err.Error())
	}
	fmt.Println(c.ID)
}

// agent runs the agent program and records how it ended.
func agent(id string) {
	c, err := load(id)
	if err != nil {
		fail(125, err.Error())
	}
	code := 125
	if err := runAgent(c); err == nil {
		code = 0
	} else if e := (*exec.ExitError)(nil); errors.As(err, &e) {
		if code = e.ExitCode(); code < 0 { // ended by a signal, as a stopped container
			code = 137
		}
	} else {
		fmt.Fprintln(os.Stderr, "stand-in podman:", err)
	}
	_ = os.WriteFile(filepath.Join(c.dir(), ".exit"), []byte(strconv.Itoa(code)), 0o600)
	_ = os.Rename(filepath.Join(c.dir(), ".exit"), filepath.Join(c.dir(), "exit"))
}

func runAgent(c *container) error {
	var s settings
	b, err := os.ReadFile(filepath.Join(home, "stand-in.json"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	workspace := c.Mounts["/app/workspace"]
	if workspace == "" || c.Mounts["/app/input"] == "" || c.Mounts["/app/output"] == "" {
		return errors.New("the run named no input, output or workspace folder")
	}
	giveBack, err := lendProject(c.Mounts["/app/workspace/project"], filepath.Join(workspace, "project"), s.ProjectInPlace)
	if err != nil {
		return err
	}
	defer giveBack()

	agentHome := filepath.Join(c.dir(), "home")
	if err := os.MkdirAll(agentHome, 0o700); err != nil {
		return err
	}
	cmd := exec.Command("bash", s.Entrypoint)
	cmd.Dir = workspace
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Env = []string{"LANG=C.UTF-8", "NO_PROXY=*", "no_proxy=*", "TMPDIR=" + agentHome}
	for k, v := range c.Env {
		if k != "PATH" {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	cmd.Env = append(cmd.Env,
		"PATH="+s.Tools+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HOME="+agentHome,
		"WORKSPACE="+workspace,
		"INPUT_FILE="+filepath.Join(c.Mounts["/app/input"], "task.json"),
		"CANCEL_FILE="+filepath.Join(c.Mounts["/app/input"], "CANCEL"),
		"OUTPUT_FILE="+filepath.Join(c.Mounts["/app/output"], "result.json"),
		"VORNIK_HELPER_DIR="+s.Tools,
		"VORNIK_CGROUP_SELF=/nonexistent", // this process group's memory peak is not a container's
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	c.PID = cmd.Process.Pid
	c.save()
	defer endSession()
	return cmd.Wait()
}

// endSession ends what the agent left running: nothing in a container outlives
// it. A tool runs under timeout(1), in a process group of its own, so the
// signal to the agent's group misses it, and a cancelled tool worked on
// (GitHub #1539). This process leads the session that all of them are in.
func endSession() {
	self := strconv.Itoa(os.Getpid())
	stats, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, p := range stats {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		// pid (name) state ppid pgrp session ...; the name may hold spaces.
		rest := string(b[strings.LastIndexByte(string(b), ')')+1:])
		pid := filepath.Base(filepath.Dir(p))
		if f := strings.Fields(rest); len(f) > 3 && f[3] == self && pid != self {
			n, _ := strconv.Atoi(pid)
			_ = syscall.Kill(n, syscall.SIGKILL)
		}
	}
}

// lendProject puts the project's folder inside the workspace while the agent
// runs. A bind mount needs rights a test does not have, and the agent refuses
// a link that leaves its workspace, so the folder itself moves and a link
// stands in its old place.
func lendProject(from, to string, inPlace bool) (giveBack func(), err error) {
	if from == "" {
		return func() {}, nil
	}
	if err := os.Remove(to); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("the workspace has a project folder of its own: %w", err)
	}
	if inPlace {
		return func() { _ = os.Remove(to) }, os.Symlink(from, to)
	}
	if err := os.Rename(from, to); err != nil {
		return nil, err
	}
	if err := os.Symlink(to, from); err != nil {
		return nil, errors.Join(err, os.Rename(to, from))
	}
	return func() {
		if err := errors.Join(os.Remove(from), os.Rename(to, from)); err != nil {
			fmt.Fprintln(os.Stderr, "stand-in podman: the project folder was not put back:", err)
		}
	}, nil
}

func (c *container) awaitExit(limit time.Duration) (int, bool) {
	for start := time.Now(); limit == 0 || time.Since(start) < limit; time.Sleep(20 * time.Millisecond) {
		if code, ended := c.exitCode(); ended {
			return code, true
		}
	}
	return 0, false
}

func wait(c *container) {
	code, _ := c.awaitExit(0)
	fmt.Println(code)
}

// stop ends the agent's process group. It asks first: the agent's own
// clean-up is part of what a cancel looks like.
func stop(c *container) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		if _, ended := c.exitCode(); ended {
			return
		}
		if now, err := load(c.ID); err == nil && now.PID > 0 {
			_ = syscall.Kill(-now.PID, sig)
		}
		if _, ended := c.awaitExit(2 * time.Second); ended {
			return
		}
	}
	fail(125, "the agent did not end")
}

func (c *container) state() (string, int) {
	if code, ended := c.exitCode(); ended {
		return "exited", code
	}
	return "running", 0
}

func inspect(c *container) {
	status, code := c.state()
	printJSON([]map[string]any{{"Id": c.ID, "Name": c.Name, "Image": c.Image,
		"State":  map[string]any{"Status": status, "ExitCode": code, "OOMKilled": false},
		"Config": map[string]any{"Labels": c.Labels}}})
}

func ps(args []string) {
	list := []map[string]any{}
next:
	for _, c := range all() {
		for i, a := range args {
			if a != "--filter" {
				continue
			}
			if label, ok := strings.CutPrefix(args[i+1], "label="); ok {
				if k, v, _ := strings.Cut(label, "="); c.Labels[k] != v {
					continue next
				}
			}
		}
		status, code := c.state()
		list = append(list, map[string]any{"ID": c.ID, "Names": []string{c.Name}, "Image": c.Image,
			"State": status, "ExitCode": code, "Labels": c.Labels})
	}
	printJSON(list)
}

func logs(args []string) {
	b, _ := os.ReadFile(filepath.Join(find(last(args)).dir(), "log"))
	lines := strings.SplitAfter(string(b), "\n")
	if len(args) > 2 && args[0] == "--tail" {
		if n, err := strconv.Atoi(args[1]); err == nil && n < len(lines) {
			lines = lines[len(lines)-n:]
		}
	}
	fmt.Print(strings.Join(lines, ""))
}

// image answers `image inspect --format F` for the two formats the runtime
// manager uses, and `image exists`.
func image(args []string) {
	if args[0] != "inspect" {
		return
	}
	if strings.Contains(strings.Join(args, " "), ".Config.Env") {
		fmt.Println(`["PATH=/usr/local/bin:/usr/bin:/bin"]`)
		return
	}
	fmt.Println("sha256:" + strings.Repeat("0", 64) + "\t{}")
}

func printJSON(v any) {
	_ = json.NewEncoder(os.Stdout).Encode(v)
}
