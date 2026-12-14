package downloader

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sajadabedi/reeleel/internal/config"
)

type mockBin struct {
	stdout string
	stderr string
	err    error
}

func mockDepEnv(bins map[string]mockBin) (func(string) (string, error), fakeRunner) {
	lookPath := func(name string) (string, error) {
		if _, ok := bins[name]; ok {
			return "/usr/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
	runner := fakeRunner{
		fn: func(_ context.Context, path string, _ ...string) ([]byte, []byte, error) {
			name := strings.TrimPrefix(path, "/usr/bin/")
			b, ok := bins[name]
			if !ok {
				return nil, nil, errors.New("unexpected binary")
			}
			return []byte(b.stdout), []byte(b.stderr), b.err
		},
	}
	return lookPath, runner
}

func TestCheckDependenciesQuickJSNGAndFallbacks(t *testing.T) {
	t.Run("quickjs-ng 0.18.0 with exit status 1 on --help", func(t *testing.T) {
		lookPath, runner := mockDepEnv(map[string]mockBin{
			"yt-dlp":  {stdout: "2026.12.06\n"},
			"ffprobe": {stdout: "ffprobe version 9.1\n"},
			"ffmpeg":  {stdout: "ffmpeg version 9.1\n"},
			"qjs":     {stdout: "QuickJS-ng version 0.18.0\nusage: qjs [options]\n", err: errors.New("exit status 1")},
		})

		rep := checkDependenciesWith(context.Background(), config.Config{
			YTDLPBin:        "yt-dlp",
			FFProbeBin:      "ffprobe",
			FFmpegBin:       "ffmpeg",
			YTDLPJSRuntimes: "auto",
		}, lookPath, runner)

		if !rep.YTDLP.Supported || rep.YTDLP.Version != "2026.12.06" || !rep.FFProbe.Supported || !rep.FFmpeg.Supported {
			t.Fatalf("unexpected core binary status: %+v", rep)
		}
		if !rep.JSRuntime.Found || !rep.JSRuntime.Supported || rep.JSRuntime.Runtime != "quickjs-ng" || rep.JSRuntime.Arg != "quickjs" || rep.JSRuntime.Version != "0.18.0" || rep.JSRuntime.Warning != "" {
			t.Fatalf("unexpected quickjs-ng status: %+v", rep.JSRuntime)
		}
		args, disable := rep.ResolvedJSRuntimes()
		if disable || !reflect.DeepEqual(args, []string{"quickjs"}) {
			t.Fatalf("ResolvedJSRuntimes() = (%v, %v), want ([quickjs], false)", args, disable)
		}
		if got := rep.JSRuntimeFingerprint(); got != "auto|quickjs-ng|0.18.0" {
			t.Fatalf("JSRuntimeFingerprint() = %q", got)
		}
	})

	t.Run("quickjs-ng 0.11.0 emits slow-solver warning", func(t *testing.T) {
		lookPath, runner := mockDepEnv(map[string]mockBin{
			"yt-dlp":  {stdout: "ok\n"},
			"ffprobe": {stdout: "ok\n"},
			"ffmpeg":  {stdout: "ok\n"},
			"qjs":     {stderr: "QuickJS-ng version 0.11.0\n", err: errors.New("exit status 1")},
		})
		rep := checkDependenciesWith(context.Background(), config.Config{YTDLPJSRuntimes: "quickjs"}, lookPath, runner)
		if !rep.JSRuntime.Supported || !strings.Contains(rep.JSRuntime.Warning, "0.12.0") {
			t.Fatalf("expected supported quickjs-ng 0.11.0 with slow warning, got %+v", rep.JSRuntime)
		}
	})

	t.Run("deno 2.0.6 rejected and auto falls back to node 22", func(t *testing.T) {
		lookPath, runner := mockDepEnv(map[string]mockBin{
			"yt-dlp":  {stdout: "ok\n"},
			"ffprobe": {stdout: "ok\n"},
			"ffmpeg":  {stdout: "ok\n"},
			"deno":    {stdout: "deno 2.0.6 (release, x86_64-unknown-linux-musl)\n"},
			"node":    {stdout: "v22.14.0\n"},
		})
		rep := checkDependenciesWith(context.Background(), config.Config{YTDLPJSRuntimes: "auto"}, lookPath, runner)
		if !rep.JSRuntime.Supported || rep.JSRuntime.Runtime != "node" || rep.JSRuntime.Arg != "node" {
			t.Fatalf("expected fallback to node 22, got %+v", rep.JSRuntime)
		}

		denoRep := checkDependenciesWith(context.Background(), config.Config{YTDLPJSRuntimes: "deno"}, lookPath, runner)
		if !denoRep.JSRuntime.Found || denoRep.JSRuntime.Supported || !strings.Contains(denoRep.JSRuntime.Error, "2.3.0") {
			t.Fatalf("expected deno 2.0.6 unsupported error, got %+v", denoRep.JSRuntime)
		}
	})

	t.Run("node 20 rejected", func(t *testing.T) {
		lookPath, runner := mockDepEnv(map[string]mockBin{
			"yt-dlp":  {stdout: "ok\n"},
			"ffprobe": {stdout: "ok\n"},
			"ffmpeg":  {stdout: "ok\n"},
			"node":    {stdout: "v20.18.0\n"},
		})
		rep := checkDependenciesWith(context.Background(), config.Config{YTDLPJSRuntimes: "node"}, lookPath, runner)
		if !rep.JSRuntime.Found || rep.JSRuntime.Supported || !strings.Contains(rep.JSRuntime.Error, "22.0.0") {
			t.Fatalf("expected node 20 unsupported, got %+v", rep.JSRuntime)
		}
	})

	t.Run("YTDLP_JS_RUNTIMES=none disables js runtimes", func(t *testing.T) {
		lookPath, runner := mockDepEnv(map[string]mockBin{
			"yt-dlp":  {stdout: "1.0\n"},
			"ffprobe": {stdout: "1.0\n"},
			"ffmpeg":  {stdout: "1.0\n"},
		})
		rep := checkDependenciesWith(context.Background(), config.Config{YTDLPJSRuntimes: "none"}, lookPath, runner)
		args, disable := rep.ResolvedJSRuntimes()
		if !disable || len(args) != 0 || rep.JSRuntime.Configured != "none" || rep.JSRuntime.Warning == "" {
			t.Fatalf("expected disabled js runtime, got rep=%+v args=%v disable=%v", rep.JSRuntime, args, disable)
		}
	})

	t.Run("missing binaries report clear errors", func(t *testing.T) {
		lookPath, runner := mockDepEnv(nil)
		rep := checkDependenciesWith(context.Background(), config.Config{YTDLPJSRuntimes: "auto"}, lookPath, runner)
		if rep.YTDLP.Found || rep.FFProbe.Found || rep.FFmpeg.Found || rep.JSRuntime.Found {
			t.Fatalf("expected all binaries missing, got %+v", rep)
		}
		if rep.YTDLP.Error == "" || rep.FFProbe.Error == "" || rep.FFmpeg.Error == "" || rep.JSRuntime.Error == "" {
			t.Fatalf("expected clear errors for missing binaries, got %+v", rep)
		}
	})
}
