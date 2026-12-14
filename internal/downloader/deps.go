package downloader

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sajadabedi/reeleel/internal/config"
)

const depCheckTimeout = 3 * time.Second

type runtimeRule struct {
	regex    *regexp.Regexp
	minVer   []int
	minLabel string
	warning  string
}

var (
	quickJSVersionRegex = regexp.MustCompile(`(?m)^QuickJS(-ng)?\s+version\s+(\S+)`)
	runtimeRules        = map[string]runtimeRule{
		"deno": {regexp.MustCompile(`(?m)^deno\s+(\S+)`), []int{2, 3, 0}, "2.3.0", ""},
		"node": {regexp.MustCompile(`(?m)^v(\S+)`), []int{22, 0, 0}, "22.0.0", ""},
		"bun":  {regexp.MustCompile(`(?m)^(\S+)`), []int{1, 2, 11}, "1.2.11", "bun support in yt-dlp is deprecated; quickjs-ng or deno is recommended"},
	}
)

// BinaryStatus reports the availability and version of a required CLI dependency.
type BinaryStatus struct {
	Found     bool   `json:"found"`
	Path      string `json:"path,omitempty"`
	Version   string `json:"version,omitempty"`
	Supported bool   `json:"supported"`
	Error     string `json:"error,omitempty"`
}

// JSRuntimeStatus reports the configured and probed external JavaScript runtime for yt-dlp.
type JSRuntimeStatus struct {
	Configured string   `json:"configured"`
	Runtime    string   `json:"runtime,omitempty"`
	Arg        string   `json:"arg,omitempty"`
	Args       []string `json:"args,omitempty"`
	Path       string   `json:"path,omitempty"`
	Version    string   `json:"version,omitempty"`
	Found      bool     `json:"found"`
	Supported  bool     `json:"supported"`
	Warning    string   `json:"warning,omitempty"`
	Error      string   `json:"error,omitempty"`
}

// DependencyReport captures probed status for yt-dlp, ffprobe, ffmpeg, and the JS runtime.
type DependencyReport struct {
	YTDLP     BinaryStatus    `json:"yt_dlp"`
	FFProbe   BinaryStatus    `json:"ffprobe"`
	FFmpeg    BinaryStatus    `json:"ffmpeg"`
	JSRuntime JSRuntimeStatus `json:"js_runtime"`
}

// ResolvedJSRuntimes returns the CLI runtime arguments to pass to yt-dlp and whether to pass --no-js-runtimes.
func (r DependencyReport) ResolvedJSRuntimes() (args []string, disable bool) {
	if strings.EqualFold(strings.TrimSpace(r.JSRuntime.Configured), "none") {
		return nil, true
	}
	if len(r.JSRuntime.Args) > 0 {
		return append([]string(nil), r.JSRuntime.Args...), false
	}
	if r.JSRuntime.Found && r.JSRuntime.Supported && r.JSRuntime.Arg != "" {
		return []string{r.JSRuntime.Arg}, false
	}
	return nil, false
}

// JSRuntimeFingerprint returns a stable identifier of the active JS runtime configuration and version.
func (r DependencyReport) JSRuntimeFingerprint() string {
	return r.JSRuntime.Configured + "|" + r.JSRuntime.Runtime + "|" + r.JSRuntime.Version
}

// CheckDependencies inspects yt-dlp, ffprobe, ffmpeg, and configured yt-dlp JS runtimes on the host.
func CheckDependencies(ctx context.Context, cfg config.Config) DependencyReport {
	return checkDependenciesWith(ctx, cfg, exec.LookPath, ExecRunner{})
}

func checkDependenciesWith(
	ctx context.Context,
	cfg config.Config,
	lookPath func(string) (string, error),
	runner CommandRunner,
) DependencyReport {
	ytdlpBin := strings.TrimSpace(cfg.YTDLPBin)
	if ytdlpBin == "" {
		ytdlpBin = "yt-dlp"
	}
	ffprobeBin := strings.TrimSpace(cfg.FFProbeBin)
	if ffprobeBin == "" {
		ffprobeBin = "ffprobe"
	}
	ffmpegBin := strings.TrimSpace(cfg.FFmpegBin)
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}

	return DependencyReport{
		YTDLP:     checkBinary(ctx, ytdlpBin, []string{"--version"}, lookPath, runner),
		FFProbe:   checkBinary(ctx, ffprobeBin, []string{"-version"}, lookPath, runner),
		FFmpeg:    checkBinary(ctx, ffmpegBin, []string{"-version"}, lookPath, runner),
		JSRuntime: checkJSRuntimes(ctx, cfg.YTDLPJSRuntimes, lookPath, runner),
	}
}

func checkBinary(
	ctx context.Context,
	bin string,
	args []string,
	lookPath func(string) (string, error),
	runner CommandRunner,
) BinaryStatus {
	resolved, err := lookPath(bin)
	if err != nil {
		return BinaryStatus{Error: fmt.Sprintf("%s not found: %v", bin, err)}
	}

	runCtx, cancel := context.WithTimeout(ctx, depCheckTimeout)
	defer cancel()

	stdout, stderr, runErr := runner.Run(runCtx, resolved, args...)
	combined := strings.TrimSpace(string(stdout))
	if combined == "" {
		combined = strings.TrimSpace(string(stderr))
	}
	version := firstLine(combined)
	if runErr != nil {
		msg := version
		if msg == "" {
			msg = runErr.Error()
		}
		return BinaryStatus{
			Found:   true,
			Path:    resolved,
			Version: version,
			Error:   fmt.Sprintf("%s check failed: %s", bin, msg),
		}
	}

	return BinaryStatus{
		Found:     true,
		Path:      resolved,
		Version:   version,
		Supported: true,
	}
}

func checkJSRuntimes(
	ctx context.Context,
	configured string,
	lookPath func(string) (string, error),
	runner CommandRunner,
) JSRuntimeStatus {
	mode, specs, err := config.ParseJSRuntimes(configured)
	if err != nil {
		return JSRuntimeStatus{Configured: configured, Error: err.Error()}
	}
	if mode == "none" {
		return JSRuntimeStatus{
			Configured: "none",
			Warning:    "JavaScript runtime disabled (YTDLP_JS_RUNTIMES=none); YouTube extraction may be degraded",
		}
	}

	isAuto := mode == "auto"
	if isAuto {
		specs = []config.JSRuntimeSpec{{Name: "quickjs"}, {Name: "deno"}, {Name: "node"}}
	}

	var supported []JSRuntimeStatus
	var supportedArgs []string
	var firstUnsupported, firstMissing *JSRuntimeStatus
	var skippedWarnings []string

	for _, spec := range specs {
		st := probeJSRuntime(ctx, spec, lookPath, runner)
		if st.Found && st.Supported {
			supported = append(supported, st)
			supportedArgs = append(supportedArgs, st.Arg)
			if isAuto {
				break
			}
			continue
		}
		if !isAuto && st.Error != "" {
			skippedWarnings = append(skippedWarnings, st.Error)
		}
		if st.Found && firstUnsupported == nil {
			cp := st
			firstUnsupported = &cp
		} else if !st.Found && firstMissing == nil {
			cp := st
			firstMissing = &cp
		}
	}

	if len(supported) > 0 {
		out := supported[0]
		out.Configured = configured
		if isAuto {
			out.Configured = "auto"
		}
		out.Args = supportedArgs
		if len(skippedWarnings) > 0 {
			if out.Warning != "" {
				out.Warning += "; "
			}
			out.Warning += strings.Join(skippedWarnings, "; ")
		}
		return out
	}

	if firstUnsupported != nil {
		firstUnsupported.Configured = configured
		return *firstUnsupported
	}
	if isAuto {
		return JSRuntimeStatus{
			Configured: "auto",
			Error:      "no supported JavaScript runtime found (checked qjs, deno, node)",
		}
	}
	firstMissing.Configured = configured
	return *firstMissing
}

func probeJSRuntime(
	ctx context.Context,
	spec config.JSRuntimeSpec,
	lookPath func(string) (string, error),
	runner CommandRunner,
) JSRuntimeStatus {
	bin := spec.DefaultBinary()
	resolved, err := lookPath(bin)
	if err != nil {
		return JSRuntimeStatus{
			Runtime: spec.Name,
			Arg:     spec.Arg(),
			Error:   fmt.Sprintf("%s (%s) not found: %v", spec.Name, bin, err),
		}
	}

	runCtx, cancel := context.WithTimeout(ctx, depCheckTimeout)
	defer cancel()

	if spec.Name == "quickjs" {
		// QuickJS has no --version flag and --help exits with status code 1.
		stdout, stderr, runErr := runner.Run(runCtx, resolved, "--help")
		combined := strings.TrimSpace(string(stdout) + "\n" + string(stderr))
		st := JSRuntimeStatus{Runtime: "quickjs", Arg: spec.Arg(), Path: resolved, Found: true}
		if runErr != nil && !strings.Contains(combined, "QuickJS") {
			st.Error = fmt.Sprintf("quickjs check failed: %v", runErr)
			return st
		}
		m := quickJSVersionRegex.FindStringSubmatch(combined)
		if len(m) < 3 {
			st.Error = "could not parse quickjs version from --help output"
			return st
		}
		version := m[2]
		vt := parseVersionTuple(version)
		st.Version = version
		if m[1] == "-ng" {
			st.Runtime = "quickjs-ng"
			st.Supported = compareVersionTuples(vt, []int{0}) > 0
			if !st.Supported {
				st.Error = fmt.Sprintf("quickjs-ng version %s is not supported", version)
			} else if compareVersionTuples(vt, []int{0, 12, 0}) < 0 {
				st.Warning = fmt.Sprintf("quickjs-ng %s is older than 0.12.0 and may solve YouTube JS challenges slowly", version)
			}
			return st
		}
		st.Supported = compareVersionTuples(vt, []int{2023, 12, 9}) >= 0
		if !st.Supported {
			st.Error = fmt.Sprintf("quickjs version %s is below minimum 2023-12-9 required by yt-dlp", version)
		} else if compareVersionTuples(vt, []int{2025, 4, 26}) < 0 {
			st.Warning = fmt.Sprintf("quickjs %s is older than 2025-04-26 and may solve YouTube JS challenges slowly", version)
		}
		return st
	}

	rule := runtimeRules[spec.Name]
	st := JSRuntimeStatus{Runtime: spec.Name, Arg: spec.Arg(), Path: resolved, Found: true}
	stdout, stderr, runErr := runner.Run(runCtx, resolved, "--version")
	combined := strings.TrimSpace(string(stdout) + "\n" + string(stderr))
	if runErr != nil {
		st.Error = fmt.Sprintf("%s check failed: %v", spec.Name, runErr)
		return st
	}
	m := rule.regex.FindStringSubmatch(combined)
	if len(m) < 2 {
		st.Error = fmt.Sprintf("could not parse %s version", spec.Name)
		return st
	}
	st.Version = m[1]
	st.Supported = compareVersionTuples(parseVersionTuple(st.Version), rule.minVer) >= 0
	if !st.Supported {
		st.Error = fmt.Sprintf("%s version %s is below minimum %s required by yt-dlp", spec.Name, st.Version, rule.minLabel)
	} else {
		st.Warning = rule.warning
	}
	return st
}

func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func parseVersionTuple(raw string) []int {
	if idx := strings.IndexByte(raw, '+'); idx >= 0 {
		raw = raw[:idx]
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '.' || r == '-'
	})
	var out []int
	for _, part := range parts {
		if part == "" {
			break
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			break
		}
		out = append(out, n)
	}
	return out
}

func compareVersionTuples(a, b []int) int {
	n := len(a)
	if len(b) > n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		var av, bv int
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av < bv {
			return -1
		}
		if av > bv {
			return 1
		}
	}
	return 0
}
