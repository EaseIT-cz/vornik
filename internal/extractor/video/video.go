// Package video implements the video extractor for the document pipeline.
//
// Video needs no video-capable model, because it decomposes into the two
// modalities the system already handles: sampled keyframes are images, and
// the audio track is speech that whisper turns into text. That is the whole
// design — one mechanism, reused, rather than a third special case.
//
// Approach: ffprobe (metadata) and ffmpeg (frame sampling), run in the
// pinned agent image through the sandbox runner (process-spawn law S5b,
// https://docs.vornik.io §7), like the
// other media extractors: an uploaded video is untrusted input, parsed in a
// network-less, memory-bounded one-shot, never on the daemon host. A CGO
// binding would conflict with the daemon's CGO_ENABLED=0 posture and lag
// upstream releases.
//
// Frame sampling is uniform-interval, not scene-change detection. Uniform is
// predictable and cheap, and adequate for "what is this video about"; the
// cost is that anything shorter than the interval may appear in no frame,
// which is why the frame-manifest section says so in as many words rather
// than leaving a reader to assume the frames are exhaustive.
//
// see LLD § https://docs.vornik.io §4.6
package video

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/extractor"
	"vornik.io/vornik/internal/sandboxtool"
)

// Name identifies this extractor on every extracted_documents row.
const Name = "vornik-extract-video"

// Version is bumped when the extraction logic changes enough to justify
// re-running over historical artifacts.
const Version = "0.1.0"

const (

	// defaultMaxFrames / defaultMinIntervalSeconds bound a sampling run.
	// Eight frames covers a short clip's arc without turning a one-hour
	// recording into a flipbook; the interval floor stops a 10-second clip
	// from producing eight near-identical frames.
	defaultMaxFrames          = 8
	defaultMinIntervalSeconds = 5

	sectionMetadata = "001-metadata"
	sectionFrames   = "002-frames"
)

// inputName is the fixed name the video has in /in: the operator's file name
// never reaches argv.
const inputName = "video"

// Extractor implements extractor.Extractor for video files. Stateless
// across calls.
type Extractor struct {
	sandbox     sandboxtool.Sandbox
	maxFrames   int
	minInterval int
}

// New returns an extractor that runs ffprobe/ffmpeg through sb, with the
// built-in sampling bounds. A nil sb makes every extraction "not available".
func New(sb sandboxtool.Sandbox) *Extractor { return &Extractor{sandbox: sb} }

// NewWithOptions lets the operator (and tests) override the sampling
// bounds. Zero values fall back to the defaults.
func NewWithOptions(sb sandboxtool.Sandbox, maxFrames, minIntervalSeconds int) *Extractor {
	return &Extractor{
		sandbox:     sb,
		maxFrames:   maxFrames,
		minInterval: minIntervalSeconds,
	}
}

// Name implements extractor.Extractor.
func (*Extractor) Name() string { return Name }

// Version implements extractor.Extractor.
func (*Extractor) Version() string { return Version }

// ffprobeOutput is the subset of `ffprobe -print_format json` we read.
type ffprobeOutput struct {
	Format struct {
		Duration   string `json:"duration"`
		FormatName string `json:"format_name"`
	} `json:"format"`
	Streams []struct {
		CodecType  string `json:"codec_type"`
		CodecName  string `json:"codec_name"`
		Width      int    `json:"width"`
		Height     int    `json:"height"`
		RFrameRate string `json:"r_frame_rate"`
	} `json:"streams"`
}

// Extract probes the video, samples keyframes, and returns metadata plus a
// frame manifest.
//
// It deliberately does NOT fail when a step degrades: a video whose frames
// could not be sampled still yields its metadata, because a partial answer
// an operator can see beats a failed task that explains nothing. What it
// will not do is imply coverage it does not have — the manifest states the
// interval and that visual timing cannot be cited precisely.
func (e *Extractor) Extract(ctx context.Context, src extractor.Source) (extractor.Result, error) {
	if src.FilePath == "" {
		return extractor.Result{}, fmt.Errorf("video: source file path is empty")
	}
	if e.sandbox == nil {
		return extractor.Result{}, fmt.Errorf("video: ffprobe: %w (no sandbox runner)", sandboxtool.ErrNotAvailable)
	}

	probe, probeErr := e.runFFprobe(ctx, src.FilePath)
	if probeErr != nil {
		return extractor.Result{}, probeErr
	}

	meta, duration, hasAudio := metadataFromProbe(src, probe)

	interval, wanted := e.samplingPlan(duration)
	frames, unreadable, frameErr := e.sampleFrames(ctx, src.FilePath, interval, wanted)
	if frameErr != nil {
		meta.Extra["frame_sampling_error"] = frameErr.Error()
	}
	meta.Extra["frames_sampled"] = strconv.Itoa(len(frames))
	if unreadable > 0 {
		meta.Extra["frames_unreadable"] = strconv.Itoa(unreadable)
	}
	meta.Extra["frame_interval_seconds"] = strconv.Itoa(interval)

	sections := []extractor.Section{{
		SectionID: sectionMetadata,
		Title:     meta.Title,
		Content:   renderMetadata(meta, hasAudio),
	}, {
		SectionID: sectionFrames,
		Title:     "Sampled frames",
		Content:   renderFrameManifest(frames, interval, frameErr, unreadable),
	}}
	outline := []extractor.OutlineEntry{
		{SectionID: sectionMetadata, Title: meta.Title, Depth: 0, TextBytes: len(sections[0].Content)},
		{SectionID: sectionFrames, Title: "Sampled frames", Depth: 0, TextBytes: len(sections[1].Content)},
	}

	files := make([]extractor.ProducedFile, 0, len(frames))
	for _, f := range frames {
		files = append(files, extractor.ProducedFile{RelPath: f.name, Content: f.content})
	}

	return extractor.Result{
		Metadata: meta,
		Outline:  outline,
		Sections: sections,
		Files:    files,
	}, nil
}

// samplingPlan converts a duration into (interval, frame count), honouring
// the interval floor so a short clip does not yield near-identical frames.
func (e *Extractor) samplingPlan(durationSeconds float64) (interval, frames int) {
	maxFrames := e.maxFrames
	if maxFrames <= 0 {
		maxFrames = defaultMaxFrames
	}
	minInterval := e.minInterval
	if minInterval <= 0 {
		minInterval = defaultMinIntervalSeconds
	}
	if durationSeconds <= 0 {
		// Unknown duration: take the floor interval and let the frame cap
		// bound the run.
		return minInterval, maxFrames
	}
	interval = int(durationSeconds) / maxFrames
	if interval < minInterval {
		interval = minInterval
	}
	frames = int(durationSeconds)/interval + 1
	if frames > maxFrames {
		frames = maxFrames
	}
	if frames < 1 {
		frames = 1
	}
	return interval, frames
}

type frame struct {
	name    string
	content []byte
}

// sampleFrames runs one ffmpeg pass in the sandbox writing JPEG frames at
// a fixed rate into /out, then reads them back as bytes for the Runner to
// persist.
func (e *Extractor) sampleFrames(ctx context.Context, path string, interval, wanted int) ([]frame, int, error) {
	res, err := e.sandbox.Run(ctx, sandboxtool.Spec{
		Feature:    sandboxtool.FeatureVideo,
		Entrypoint: "ffmpeg",
		// The input guard pins the protocol and demuxer (GitHub #348).
		Args: slices.Concat([]string{
			"-nostdin", "-loglevel", "error", "-threads", sandboxtool.FFmpegThreads, "-filter_threads", sandboxtool.FFmpegThreads,
		}, sandboxtool.FFmpegInputGuard(), []string{
			"-i", "/in/" + inputName, "-threads", sandboxtool.FFmpegThreads,
			// The first frame, then the first at least interval seconds
			// after the last one kept. fps=1/<interval> emitted no frame at
			// all from a clip shorter than the interval (S5b e2e,
			// 2026-09-26); select keeps frame 0 whatever the length.
			"-vf", fmt.Sprintf(`select=isnan(prev_selected_t)+gte(t-prev_selected_t\,%d)`, interval),
			"-fps_mode", "vfr",
			"-frames:v", strconv.Itoa(wanted),
			"-q:v", "3",
			"/out/frame-%03d.jpg",
		}),
		Inputs: []sandboxtool.Input{{Name: inputName, Path: path}},
	})
	if err != nil {
		return nil, 0, fmt.Errorf("ffmpeg frame sampling failed: %w", err)
	}
	defer res.Close()
	outDir := res.OutDir

	entries, err := os.ReadDir(outDir)
	if err != nil {
		return nil, 0, fmt.Errorf("read frame dir: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".jpg") {
			names = append(names, ent.Name())
		}
	}
	// Deterministic order: the manifest's frame numbering must match the
	// timestamps it claims.
	sort.Strings(names)

	out := make([]frame, 0, len(names))
	unreadable := 0
	seen := make(map[int]bool, len(names))
	maxIdx := 0
	for _, n := range names {
		if idx := frameIndex(n); idx > 0 {
			seen[idx] = true
			if idx > maxIdx {
				maxIdx = idx
			}
		}
		data, err := os.ReadFile(filepath.Join(outDir, n))
		if err != nil {
			unreadable++
			continue
		}
		out = append(out, frame{name: n, content: data})
	}
	// A gap in the numbering (frame-003 present, frame-002 absent)
	// is a frame that cannot be shown either: count it, so later
	// offsets and the reported count stay honest (issue #1648).
	for idx := 1; idx <= maxIdx; idx++ {
		if !seen[idx] {
			unreadable++
		}
	}
	if len(out) == 0 {
		return nil, unreadable, fmt.Errorf("ffmpeg produced no frames")
	}
	return out, unreadable, nil
}

// frameIndex parses the 1-based %03d number from a "frame-%03d.jpg"
// name. Returns 0 when the name does not match that shape.
func frameIndex(name string) int {
	if !strings.HasPrefix(name, "frame-") || !strings.HasSuffix(name, ".jpg") {
		return 0
	}
	n, err := strconv.Atoi(name[len("frame-") : len(name)-len(".jpg")])
	if err != nil || n < 1 {
		return 0
	}
	return n
}

func renderMetadata(meta extractor.Metadata, hasAudio bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Video: %s\n", meta.Title)
	keys := make([]string, 0, len(meta.Extra))
	for k := range meta.Extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "%s: %s\n", k, meta.Extra[k])
	}
	if !hasAudio {
		b.WriteString("\nThis video has no audio track, so there is no speech to transcribe.\n")
	}
	return b.String()
}

// renderFrameManifest lists the frames and states the limits of what they
// cover.
//
// The honesty is the feature. An agent asked "what happens at the end of
// this video" will otherwise answer from the last SAMPLED frame as though it
// were the last frame — the same confident-but-unfounded shape as describing
// an image nobody looked at.
func renderFrameManifest(frames []frame, interval int, sampleErr error, unreadable int) string {
	var b strings.Builder
	if len(frames) == 0 {
		b.WriteString("No frames were sampled from this video")
		if sampleErr != nil {
			fmt.Fprintf(&b, " (%s)", sampleErr.Error())
		}
		b.WriteString(".\nNothing about the video's visual content has been established.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "%d frames sampled at a uniform %d-second interval, stored under files/:\n\n", len(frames), interval)
	for i, f := range frames {
		// Offset comes from the frame's own number, not its position
		// in the readable list: a dropped frame must not shift later
		// frames earlier (issue #1648). Fall back to position only
		// for names that do not match frame-%03d.jpg.
		offset := i * interval
		if idx := frameIndex(f.name); idx > 0 {
			offset = (idx - 1) * interval
		}
		fmt.Fprintf(&b, "- files/%s — approximately %s into the video\n", f.name, formatOffset(offset))
	}
	if unreadable > 0 {
		fmt.Fprintf(&b, "\n%d frame%s could not be read and %s not shown above; the offsets above use each frame's own number, so a missing frame does not shift the later ones.\n", unreadable, pluralize(unreadable), verbFor(unreadable))
	}
	fmt.Fprintf(&b, `
IMPORTANT — what these frames do and do not show. Sampling is UNIFORM, not
scene-aware: anything shorter than %d seconds may appear in no frame at all,
and visual timing cannot be cited more precisely than the interval. Do not
describe the video's ending from the last sampled frame, and do not state
that something never appears merely because no frame shows it. The audio
track (transcribed separately when present) carries speech timing; the
frames do not carry visual timing.
`, interval)
	return b.String()
}

// pluralize returns "" for 1 and "s" otherwise, for %d-count phrasing.
func pluralize(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func verbFor(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

func formatOffset(seconds int) string {
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	return fmt.Sprintf("%dm%02ds", seconds/60, seconds%60)
}

// Duration runs ffprobe on path in the sandbox and returns the media's
// duration in seconds and whether it has an audio track: the probe run
// Extract makes, exported so `vornikctl doctor` checks ffprobe with it.
func (e *Extractor) Duration(ctx context.Context, path string) (seconds float64, hasAudio bool, err error) {
	if e.sandbox == nil {
		return 0, false, fmt.Errorf("video: ffprobe: %w (no sandbox runner)", sandboxtool.ErrNotAvailable)
	}
	probe, err := e.runFFprobe(ctx, path)
	if err != nil {
		return 0, false, err
	}
	for _, s := range probe.Streams {
		if s.CodecType == "audio" {
			hasAudio = true
		}
	}
	return parseSeconds(probe.Format.Duration), hasAudio, nil
}

// runFFprobe reads the video's format and streams in the sandbox. ffprobe
// writes its JSON to /out (-o), so the run's combined output stays a
// diagnostic and never mixes into the parse.
func (e *Extractor) runFFprobe(ctx context.Context, path string) (*ffprobeOutput, error) {
	res, err := e.sandbox.Run(ctx, sandboxtool.Spec{
		Feature:    sandboxtool.FeatureVideo,
		Entrypoint: "ffprobe",
		// The input guard pins the protocol and demuxer (GitHub #348).
		Args: slices.Concat([]string{
			"-v", "error",
			"-print_format", "json",
			"-show_format", "-show_streams",
			"-o", "/out/probe.json",
		}, sandboxtool.FFmpegInputGuard(), []string{"/in/" + inputName}),
		Inputs: []sandboxtool.Input{{Name: inputName, Path: path}},
	})
	if err != nil {
		return nil, fmt.Errorf("video: ffprobe: %w", err)
	}
	defer res.Close()
	raw, err := os.ReadFile(filepath.Join(res.OutDir, "probe.json"))
	if err != nil {
		return nil, fmt.Errorf("video: ffprobe wrote no output: %w", err)
	}
	var out ffprobeOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("video: parse ffprobe JSON: %w", err)
	}
	return &out, nil
}

func parseSeconds(s string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

// parseFrameRate converts ffprobe's "30000/1001" rational into fps.
func parseFrameRate(s string) float64 {
	parts := strings.SplitN(strings.TrimSpace(s), "/", 2)
	if len(parts) != 2 {
		return 0
	}
	num, err1 := strconv.ParseFloat(parts[0], 64)
	den, err2 := strconv.ParseFloat(parts[1], 64)
	if err1 != nil || err2 != nil || den == 0 {
		return 0
	}
	return num / den
}

func titleFromSource(src extractor.Source) string {
	name := src.OriginalName
	if name == "" {
		name = filepath.Base(src.FilePath)
	}
	if ext := filepath.Ext(name); ext != "" {
		name = strings.TrimSuffix(name, ext)
	}
	if name == "" {
		return "video"
	}
	return name
}

// metadataFromProbe folds an ffprobe result into extractor.Metadata,
// returning the duration and whether an audio track exists — both of which
// drive decisions the caller makes (sampling plan, and whether to say there
// is no speech to transcribe).
func metadataFromProbe(src extractor.Source, probe *ffprobeOutput) (extractor.Metadata, float64, bool) {
	meta := extractor.Metadata{
		Title: titleFromSource(src),
		Extra: map[string]string{},
	}
	duration := parseSeconds(probe.Format.Duration)
	if duration > 0 {
		meta.DurationSeconds = int(duration)
		meta.Extra["duration_seconds"] = strconv.Itoa(int(duration))
	}
	if probe.Format.FormatName != "" {
		meta.Extra["format"] = probe.Format.FormatName
	}
	var hasAudio bool
	for _, s := range probe.Streams {
		switch s.CodecType {
		case "video":
			if s.Width > 0 && s.Height > 0 {
				meta.Extra["width"] = strconv.Itoa(s.Width)
				meta.Extra["height"] = strconv.Itoa(s.Height)
			}
			if s.CodecName != "" {
				meta.Extra["video_codec"] = s.CodecName
			}
			if fps := parseFrameRate(s.RFrameRate); fps > 0 {
				meta.Extra["fps"] = strconv.FormatFloat(fps, 'f', -1, 64)
			}
		case "audio":
			hasAudio = true
			if s.CodecName != "" {
				meta.Extra["audio_codec"] = s.CodecName
			}
		}
	}
	if hasAudio {
		meta.Extra["has_audio_track"] = "true"
	}
	return meta, duration, hasAudio
}
