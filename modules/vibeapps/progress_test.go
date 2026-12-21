// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hlog"
)

type vibePollResult struct {
	status *vibeRunStatus
	err    error
}

func vibeSequencePoller(results ...vibePollResult) (func(context.Context) (*vibeRunStatus, error), *int) {
	calls := 0
	return func(context.Context) (*vibeRunStatus, error) {
		if calls >= len(results) {
			return nil, fmt.Errorf("unexpected extra status poll")
		}
		result := results[calls]
		calls++
		return result.status, result.err
	}, &calls
}

func vibeTestURLs(context.Context) (*vibeAppURLs, error) {
	return &vibeAppURLs{Preview: "https://preview.example.test", Production: "https://production.example.test"}, nil
}

func vibeFollowTestContext() *cmdctx.Ctx {
	return &cmdctx.Ctx{Context: context.Background()}
}

func TestVibeProgressPrinterTransitions(t *testing.T) {
	var out bytes.Buffer
	printer := newVibeProgressPrinter(&out)
	printer.Print(&vibeRunStatus{Stages: []vibeRunStage{
		{Key: "BUILD", Status: "ACTIVE", Steps: []vibeRunStep{{Key: "COMPILE", Status: "ACTIVE"}, {Key: "TEST", Status: "PENDING"}}},
		{Key: "PREVIEW", Status: "PENDING"},
	}})
	first := out.String()
	for _, want := range []string{"BUILD: ACTIVE", "COMPILE: ACTIVE", "TEST: PENDING", "PREVIEW: PENDING"} {
		if !strings.Contains(first, want) {
			t.Errorf("first snapshot missing %q:\n%s", want, first)
		}
	}

	out.Reset()
	printer.Print(&vibeRunStatus{Stages: []vibeRunStage{
		{Key: "BUILD", Status: "SUCCESS", Message: &vibeStageMessage{Content: "build ready"}, Steps: []vibeRunStep{{Key: "COMPILE", Status: "SUCCESS", Message: &vibeStageMessage{Content: "compiled"}}, {Key: "TEST", Status: "PENDING"}}},
		{Key: "PREVIEW", Status: "PENDING"},
	}})
	second := out.String()
	for _, want := range []string{"BUILD: SUCCESS", "COMPILE: SUCCESS", "compiled", "build ready"} {
		if !strings.Contains(second, want) {
			t.Errorf("transition snapshot missing %q:\n%s", want, second)
		}
	}
	for _, unwanted := range []string{"PREVIEW:", "TEST:"} {
		if strings.Contains(second, unwanted) {
			t.Errorf("unchanged entry %q printed again:\n%s", unwanted, second)
		}
	}
}

func TestFollowVibeRunPreviewPrintedOnce(t *testing.T) {
	poller, calls := vibeSequencePoller(
		vibePollResult{status: &vibeRunStatus{Status: "RUNNING"}},
		vibePollResult{status: &vibeRunStatus{Status: "RUNNING", PreviewReady: true}},
		vibePollResult{status: &vibeRunStatus{Status: "SUCCESS", PreviewReady: true}},
	)
	var out bytes.Buffer
	urlCalls := 0
	err := followVibeRun(vibeFollowTestContext(), vibeRunDeployment, "app", "run", followVibeRunOptions{
		Interval: time.Nanosecond, Out: &out, statusFn: poller,
		appURLsFn: func(ctx context.Context) (*vibeAppURLs, error) { urlCalls++; return vibeTestURLs(ctx) },
	})
	if err != nil || *calls != 3 {
		t.Fatalf("follow: err=%v calls=%d", err, *calls)
	}
	if got := strings.Count(out.String(), "Preview URL:"); got != 1 {
		t.Fatalf("preview lines = %d, output:\n%s", got, out.String())
	}
	if urlCalls != 1 {
		t.Fatalf("app URL lookups = %d, want 1", urlCalls)
	}
}

func TestFollowVibeRunSuccess(t *testing.T) {
	poller, _ := vibeSequencePoller(vibePollResult{status: &vibeRunStatus{Status: "SUCCESS"}})
	var out bytes.Buffer
	if err := followVibeRun(vibeFollowTestContext(), vibeRunOnboarding, "app", "run", followVibeRunOptions{
		Out: &out, statusFn: poller, appURLsFn: vibeTestURLs,
	}); err != nil {
		t.Fatalf("follow: %v", err)
	}
	if !strings.Contains(out.String(), "Production URL: https://production.example.test") {
		t.Fatalf("output:\n%s", out.String())
	}
}

func TestFollowVibeRunFailure(t *testing.T) {
	tests := []struct {
		name     string
		failure  *vibeFailure
		contains []string
		absent   string
	}{
		{name: "summary and fix", failure: &vibeFailure{ShortSummary: "build failed", SuggestedFix: "fix the package"}, contains: []string{"Failure: build failed", "Suggested fix: fix the package"}},
		{name: "missing fields", failure: &vibeFailure{}, absent: "Failure:"},
		{name: "missing failure", absent: "Failure:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			poller, _ := vibeSequencePoller(vibePollResult{status: &vibeRunStatus{Status: "FAILED", Stages: []vibeRunStage{{Key: "BUILD", Status: "FAILED", Failure: tt.failure}}}})
			var errOut bytes.Buffer
			err := followVibeRun(vibeFollowTestContext(), vibeRunDeployment, "app", "run", followVibeRunOptions{ErrOut: &errOut, statusFn: poller})
			if err == nil {
				t.Fatal("FAILED run returned nil")
			}
			for _, want := range tt.contains {
				if !strings.Contains(errOut.String(), want) {
					t.Errorf("error output missing %q: %s", want, errOut.String())
				}
			}
			if tt.absent != "" && strings.Contains(errOut.String(), tt.absent) {
				t.Errorf("unexpected %q in %s", tt.absent, errOut.String())
			}
		})
	}
}

func TestFollowVibeRunPublishGate(t *testing.T) {
	for _, owner := range []vibeRunOwner{vibeRunOnboarding, vibeRunDeployment} {
		t.Run(string(owner), func(t *testing.T) {
			poller, _ := vibeSequencePoller(vibePollResult{status: &vibeRunStatus{Status: "WAITING", Stages: []vibeRunStage{{Key: "PUBLISH_GATE", Status: "WAITING"}}}})
			var out bytes.Buffer
			if err := followVibeRun(vibeFollowTestContext(), owner, "app", "run", followVibeRunOptions{Out: &out, statusFn: poller}); err != nil {
				t.Fatalf("gate stop: %v", err)
			}
			for _, decision := range []string{"approve", "reject"} {
				want := "harness execute " + owner.noun() + ":" + decision + " app/run\n"
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing exact command %q:\n%s", want, out.String())
				}
			}
		})
	}
}

func TestFollowVibeRunSecurityGate(t *testing.T) {
	stage := vibeRunStage{Key: "SECURITY", Status: "WAITING"}
	stage.Details.AwaitingApproval = true
	poller, _ := vibeSequencePoller(vibePollResult{status: &vibeRunStatus{Status: "WAITING", Stages: []vibeRunStage{stage}}})
	var out bytes.Buffer
	if err := followVibeRun(vibeFollowTestContext(), vibeRunDeployment, "app", "run", followVibeRunOptions{Out: &out, statusFn: poller}); err != nil {
		t.Fatalf("gate stop: %v", err)
	}
	if !strings.Contains(out.String(), "harness execute vibeapp_deployment:approve app/run --gate security") ||
		!strings.Contains(out.String(), "harness execute vibeapp_deployment:reject app/run --gate security") {
		t.Fatalf("security commands missing:\n%s", out.String())
	}
}

func TestFollowVibeRunRejectsNonProgressStates(t *testing.T) {
	security := vibeRunStage{Key: "SECURITY", Status: "WAITING"}
	tests := []struct {
		name   string
		status *vibeRunStatus
		want   string
	}{
		{name: "waiting with empty stages", status: &vibeRunStatus{Status: "WAITING"}, want: "waiting stages: none"},
		{name: "waiting at unknown stage", status: &vibeRunStatus{Status: "WAITING", Stages: []vibeRunStage{{Key: "MYSTERY", Status: "WAITING"}}}, want: "waiting stages: MYSTERY"},
		{name: "security without approval", status: &vibeRunStatus{Status: "WAITING", Stages: []vibeRunStage{security}}, want: "waiting stages: SECURITY"},
		{name: "unknown top-level status", status: &vibeRunStatus{Status: "CANCELLED"}, want: `unknown deployment run status "CANCELLED"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			poller, calls := vibeSequencePoller(vibePollResult{status: tt.status})
			err := followVibeRun(vibeFollowTestContext(), vibeRunDeployment, "app", "run", followVibeRunOptions{
				Interval: time.Hour, Wait: true, statusFn: poller,
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) || *calls != 1 {
				t.Fatalf("err=%v calls=%d, want error containing %q after one poll", err, *calls, tt.want)
			}
		})
	}
}

func TestFollowVibeRunWaitThroughGate(t *testing.T) {
	poller, calls := vibeSequencePoller(
		vibePollResult{status: &vibeRunStatus{Status: "WAITING", Stages: []vibeRunStage{{Key: "PUBLISH_GATE", Status: "WAITING"}}}},
		vibePollResult{status: &vibeRunStatus{Status: "RUNNING"}},
		vibePollResult{status: &vibeRunStatus{Status: "SUCCESS"}},
	)
	var out bytes.Buffer
	if err := followVibeRun(vibeFollowTestContext(), vibeRunDeployment, "app", "run", followVibeRunOptions{
		Wait: true, Interval: time.Nanosecond, Out: &out, statusFn: poller, appURLsFn: vibeTestURLs,
	}); err != nil {
		t.Fatalf("--wait follow: %v", err)
	}
	if *calls != 3 || strings.Contains(out.String(), ":approve") {
		t.Fatalf("calls=%d output:\n%s", *calls, out.String())
	}
}

func TestFollowVibeRunAfterDecision(t *testing.T) {
	t.Run("stale responses settle", func(t *testing.T) {
		waiting := &vibeRunStatus{Status: "WAITING", Stages: []vibeRunStage{{Key: "PUBLISH_GATE", Status: "WAITING"}}}
		poller, calls := vibeSequencePoller(
			vibePollResult{status: waiting}, vibePollResult{status: waiting},
			vibePollResult{status: &vibeRunStatus{Status: "RUNNING"}}, vibePollResult{status: &vibeRunStatus{Status: "SUCCESS"}},
		)
		if err := followVibeRun(vibeFollowTestContext(), vibeRunDeployment, "app", "run", followVibeRunOptions{
			Interval: time.Nanosecond, statusFn: poller, appURLsFn: vibeTestURLs, afterGate: "publish", staleLimit: 4,
		}); err != nil {
			t.Fatalf("post-decision follow: %v", err)
		}
		if *calls != 4 {
			t.Fatalf("calls = %d, want 4", *calls)
		}
	})
	t.Run("stale responses bounded", func(t *testing.T) {
		waiting := &vibeRunStatus{Status: "WAITING", Stages: []vibeRunStage{{Key: "PUBLISH_GATE", Status: "WAITING"}}}
		poller, calls := vibeSequencePoller(vibePollResult{status: waiting}, vibePollResult{status: waiting}, vibePollResult{status: waiting})
		err := followVibeRun(vibeFollowTestContext(), vibeRunDeployment, "app", "run", followVibeRunOptions{
			Interval: time.Nanosecond, statusFn: poller, afterGate: "publish", staleLimit: 2,
		})
		if err == nil || !strings.Contains(err.Error(), "still WAITING") || *calls != 2 {
			t.Fatalf("err=%v calls=%d", err, *calls)
		}
	})
}

func TestFollowVibeRunSkippedStages(t *testing.T) {
	poller, calls := vibeSequencePoller(vibePollResult{status: &vibeRunStatus{Status: "SUCCESS", Stages: []vibeRunStage{{Key: "BUILD", Status: "SKIPPED"}, {Key: "SECURITY", Status: "SKIPPED"}}}})
	var out bytes.Buffer
	if err := followVibeRun(vibeFollowTestContext(), vibeRunDeployment, "app", "run", followVibeRunOptions{Out: &out, statusFn: poller, appURLsFn: vibeTestURLs}); err != nil {
		t.Fatalf("skipped stages: %v", err)
	}
	if *calls != 1 || !strings.Contains(out.String(), "BUILD: SKIPPED") || !strings.Contains(out.String(), "SECURITY: SKIPPED") {
		t.Fatalf("calls=%d output:\n%s", *calls, out.String())
	}
}

type vibeTimeoutError struct{}

func (vibeTimeoutError) Error() string   { return "timeout" }
func (vibeTimeoutError) Timeout() bool   { return true }
func (vibeTimeoutError) Temporary() bool { return true }

func TestFollowVibeRunPollRetries(t *testing.T) {
	serverError := func(message string) error {
		return &client.APIError{Status: http.StatusInternalServerError, Msg: message, Body: []byte(fmt.Sprintf(`{"status":500,"code":"internal_error","message":%q}`, message))}
	}
	t.Run("one server error", func(t *testing.T) {
		poller, calls := vibeSequencePoller(vibePollResult{err: serverError("first")}, vibePollResult{status: &vibeRunStatus{Status: "SUCCESS"}})
		if err := followVibeRun(vibeFollowTestContext(), vibeRunDeployment, "app", "run", followVibeRunOptions{Interval: time.Nanosecond, statusFn: poller, appURLsFn: vibeTestURLs}); err != nil || *calls != 2 {
			t.Fatalf("err=%v calls=%d", err, *calls)
		}
	})
	t.Run("one timeout", func(t *testing.T) {
		poller, calls := vibeSequencePoller(vibePollResult{err: vibeTimeoutError{}}, vibePollResult{status: &vibeRunStatus{Status: "SUCCESS"}})
		if err := followVibeRun(vibeFollowTestContext(), vibeRunDeployment, "app", "run", followVibeRunOptions{Interval: time.Nanosecond, statusFn: poller, appURLsFn: vibeTestURLs}); err != nil || *calls != 2 {
			t.Fatalf("err=%v calls=%d", err, *calls)
		}
	})
	t.Run("consecutive failures stop with decoded last error", func(t *testing.T) {
		poller, calls := vibeSequencePoller(vibePollResult{err: serverError("first")}, vibePollResult{err: serverError("second")}, vibePollResult{err: serverError("last")})
		err := followVibeRun(vibeFollowTestContext(), vibeRunDeployment, "app", "run", followVibeRunOptions{Interval: time.Nanosecond, statusFn: poller, maxErrors: 3})
		if err == nil || !strings.Contains(err.Error(), "internal_error: last") || *calls != 3 {
			t.Fatalf("err=%v calls=%d", err, *calls)
		}
	})
}

func TestFollowVibeRunCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	commandCtx := &cmdctx.Ctx{Context: ctx}
	poller, _ := vibeSequencePoller(vibePollResult{status: &vibeRunStatus{Status: "RUNNING"}})
	wrapped := func(ctx context.Context) (*vibeRunStatus, error) {
		cancel()
		return poller(ctx)
	}
	var out bytes.Buffer
	if err := followVibeRun(commandCtx, vibeRunOnboarding, "app", "run", followVibeRunOptions{Out: &out, statusFn: wrapped}); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if !strings.Contains(out.String(), "Resume with:") || !strings.Contains(out.String(), "harness get vibeapp_onboarding:log app/run --follow") {
		t.Fatalf("resume instructions missing:\n%s", out.String())
	}
}

func TestFollowVibeRunCancelWhileSleeping(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	commandCtx := &cmdctx.Ctx{Context: ctx}
	poller, calls := vibeSequencePoller(vibePollResult{status: &vibeRunStatus{Status: "RUNNING"}})
	sleeping := make(chan struct{})
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- followVibeRun(commandCtx, vibeRunOnboarding, "app", "run", followVibeRunOptions{
			Out: &out, statusFn: poller,
			sleepFn: func(ctx context.Context, _ time.Duration) bool {
				close(sleeping)
				<-ctx.Done()
				return false
			},
		})
	}()
	<-sleeping
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cancel while sleeping: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("follow did not stop after cancellation during sleep")
	}
	if *calls != 1 || !strings.Contains(out.String(), "Resume with:") {
		t.Fatalf("calls=%d output:\n%s", *calls, out.String())
	}
}

func TestVibeRunLogStageValidation(t *testing.T) {
	tests := []struct {
		owner vibeRunOwner
		stage string
		valid bool
	}{
		{owner: vibeRunOnboarding, stage: "SECURITY", valid: true},
		{owner: vibeRunOnboarding, stage: "PROVISION", valid: true},
		{owner: vibeRunOnboarding, stage: "MYSTERY"},
		{owner: vibeRunDeployment, stage: "SECURITY", valid: true},
		{owner: vibeRunDeployment, stage: "PROVISION"},
		{owner: vibeRunDeployment, stage: "PUBLISH_GATE", valid: true},
	}
	for _, tt := range tests {
		t.Run(string(tt.owner)+"/"+tt.stage, func(t *testing.T) {
			err := validateVibeRunLogStage(tt.owner, tt.stage)
			if (err == nil) != tt.valid {
				t.Fatalf("validate stage: err=%v, valid=%v", err, tt.valid)
			}
			if err != nil && !strings.Contains(err.Error(), "invalid --stage") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestVibeLogErrorUpstreamRejected(t *testing.T) {
	ctx := &cmdctx.Ctx{Auth: &auth.ResolvedAuth{APIUrl: "https://example.test", AccountID: "test-account"}}
	err := vibeLogError(ctx, "app", &client.APIError{Status: http.StatusBadGateway, Msg: "upstream", Body: []byte(`{"status":502,"code":"upstream_rejected","message":"upstream"}`)})
	if err == nil || !strings.Contains(err.Error(), "not available for this authentication type yet") ||
		!strings.Contains(err.Error(), "https://example.test/ng/account/test-account/all/vibe-mode/rvc/apps/app") {
		t.Fatalf("error = %v", err)
	}
}

func TestWriteVibeLogDownloadStatuses(t *testing.T) {
	tests := []struct {
		status string
		want   string
	}{
		{status: "queued", want: "retry the download shortly"},
		{status: "not_available", want: "gate stages have no pipeline logs"},
	}
	for _, tt := range tests {
		var out bytes.Buffer
		writeVibeLogDownload(&out, &vibeLogsDownload{Status: tt.status})
		if !strings.Contains(out.String(), "Download status: "+tt.status) || !strings.Contains(out.String(), tt.want) {
			t.Errorf("status %s output:\n%s", tt.status, out.String())
		}
	}
}

func TestVibeRunLogDownloadWorkflowSignedLinkOnlyStdout(t *testing.T) {
	const link = "https://example.test/archive?signature=test-secret"
	var requestPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"status": "READY", "link": link, "expires": "soon"}); err != nil {
			t.Errorf("encode response: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	logPath := t.TempDir() + "/debug.log"
	hlog.SetDebugFile(logPath)
	ctx := spaceTestContext(server.URL, "", "")
	ctx.Id = "app/run"
	ctx.Ids = map[string]string{"app": "app", "deployment": "run"}
	ctx.FlagValues = map[string]any{"space": "space", "download": true, "stage": "BUILD"}
	var out bytes.Buffer
	if err := vibeRunLogWorkflowWithWriters(ctx, vibeRunDeployment, &out, &bytes.Buffer{}); err != nil {
		t.Fatalf("download workflow: %v", err)
	}
	if requestPath != "/vibe-mode/v2/vibe-spaces/space/apps/app/deployments/run/stage/BUILD/logs/download" {
		t.Fatalf("request path = %s", requestPath)
	}
	if !strings.Contains(out.String(), "Download URL: "+link) {
		t.Fatalf("stdout missing link:\n%s", out.String())
	}
	debug, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read debug log: %v", err)
	}
	if strings.Contains(string(debug), "signature=") || strings.Contains(string(debug), link) {
		t.Fatalf("signed link leaked to debug log: %s", debug)
	}
}

func TestVibeRunLogWorkflowJSONActions(t *testing.T) {
	const link = "https://example.test/archive?signature=test-secret"
	for _, owner := range []vibeRunOwner{vibeRunOnboarding, vibeRunDeployment} {
		for _, action := range []struct {
			name  string
			flags map[string]any
		}{
			{name: "build log", flags: map[string]any{"stage": "BUILD"}},
			{name: "security log", flags: map[string]any{"stage": "SECURITY"}},
			{name: "download without expiry", flags: map[string]any{"download": true}},
			{name: "stage download with zero expiry", flags: map[string]any{"download": true, "stage": "BUILD"}},
			{name: "follow waiting gate", flags: map[string]any{"follow": true}},
		} {
			t.Run(string(owner)+"/"+action.name, func(t *testing.T) {
				base := vibeRunPath("space", "app", owner, "run")
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case base + "/status":
						if err := json.NewEncoder(w).Encode(map[string]any{
							"status": "WAITING", "previewReady": true,
							"previewUrl": "https://preview.example.test", "productionUrl": "https://production.example.test",
							"stages": []any{map[string]any{"key": "PUBLISH_GATE", "label": "Approval", "status": "WAITING", "steps": []any{}}},
						}); err != nil {
							t.Errorf("encode status: %v", err)
						}
					case base + "/logs/download":
						if err := json.NewEncoder(w).Encode(map[string]any{"status": "success", "link": link}); err != nil {
							t.Errorf("encode download: %v", err)
						}
					case base + "/stage/BUILD/logs/download":
						if err := json.NewEncoder(w).Encode(map[string]any{"status": "success", "link": link, "expires": "0001-01-01T00:00:00Z"}); err != nil {
							t.Errorf("encode stage download: %v", err)
						}
					case base + "/stage/BUILD/logs", base + "/stage/SECURITY/logs":
						if err := json.NewEncoder(w).Encode(map[string]any{"status": "SUCCESS", "lines": []string{"\x1b[33;1mbuild\x1b[0m", "plain"}}); err != nil {
							t.Errorf("encode logs: %v", err)
						}
					default:
						http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
					}
				}))
				t.Cleanup(server.Close)

				ctx := spaceTestContext(server.URL, "", "")
				ctx.Id = "app/run"
				ctx.Ids = map[string]string{"app": "app", string(owner): "run"}
				ctx.FlagValues = map[string]any{"space": "space"}
				for key, value := range action.flags {
					ctx.FlagValues[key] = value
				}
				ctx.FormatFlags.Format = "json"
				var out bytes.Buffer
				if err := vibeRunLogWorkflowWithWriters(ctx, owner, &out, &bytes.Buffer{}); err != nil {
					t.Fatalf("JSON workflow: %v\n%s", err, out.String())
				}
				var document map[string]any
				if err := json.Unmarshal(out.Bytes(), &document); err != nil {
					t.Fatalf("output is not one JSON document: %v\n%s", err, out.String())
				}
				if bytes.Contains(out.Bytes(), []byte{'\x1b'}) {
					t.Fatalf("JSON contains a raw ANSI escape: %q", out.String())
				}
				if document["owner"] != string(owner) || document["appId"] != "app" || document["runId"] != "run" {
					t.Fatalf("wrong result identity: %v", document)
				}

				switch {
				case action.flags["follow"] == true:
					if document["status"] != "WAITING" || document["waitingGate"] != "publish" || document["previewReady"] != true {
						t.Fatalf("follow result = %v", document)
					}
					if document["previewUrl"] != "https://preview.example.test" || document["productionUrl"] != "https://production.example.test" {
						t.Fatalf("follow URLs = %v", document)
					}
					stages, _ := document["stages"].([]any)
					commands, _ := document["nextCommands"].([]any)
					if len(stages) != 1 || len(commands) != 2 || !strings.Contains(commands[0].(string), ":approve app/run") || !strings.Contains(commands[1].(string), ":reject app/run") {
						t.Fatalf("follow stages/commands = %v / %v", stages, commands)
					}
				case action.flags["download"] == true:
					if document["status"] != "success" || document["link"] != link {
						t.Fatalf("download result = %v", document)
					}
					if _, present := document["expires"]; present {
						t.Fatalf("absent/zero expiry was emitted: %v", document)
					}
				default:
					if document["status"] != "SUCCESS" || document["log"] != "build\nplain" || document["stage"] != action.flags["stage"] {
						t.Fatalf("stage log result = %v", document)
					}
				}
			})
		}
	}
}

func TestVibeRunLogWorkflowTextANSI(t *testing.T) {
	for _, tt := range []struct {
		name     string
		isPty    bool
		wantANSI bool
	}{
		{name: "non-TTY strips ANSI"},
		{name: "TTY preserves ANSI", isPty: true, wantANSI: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(map[string]any{"status": "SUCCESS", "lines": []string{"\x1b[33;1mbuild\x1b[0m"}}); err != nil {
					t.Errorf("encode logs: %v", err)
				}
			}))
			t.Cleanup(server.Close)
			ctx := spaceTestContext(server.URL, "", "")
			ctx.Id = "app/run"
			ctx.Ids = map[string]string{"app": "app", "deployment": "run"}
			ctx.FlagValues = map[string]any{"space": "space", "stage": "BUILD"}
			ctx.IsPty = tt.isPty
			var out bytes.Buffer
			if err := vibeRunLogWorkflowWithWriters(ctx, vibeRunDeployment, &out, &bytes.Buffer{}); err != nil {
				t.Fatalf("text workflow: %v", err)
			}
			if got := strings.Contains(out.String(), "\x1b"); got != tt.wantANSI || !strings.Contains(out.String(), "build") {
				t.Fatalf("ANSI present = %v, want %v; output = %q", got, tt.wantANSI, out.String())
			}
		})
	}
}

func TestFollowVibeRunJSONFailure(t *testing.T) {
	status := &vibeRunStatus{Status: "FAILED", Stages: []vibeRunStage{{Key: "BUILD", Status: "FAILED", Failure: &vibeFailure{ShortSummary: "build failed", SuggestedFix: "fix source"}}}}
	poller, _ := vibeSequencePoller(vibePollResult{status: status})
	var out bytes.Buffer
	err := followVibeRun(vibeFollowTestContext(), vibeRunDeployment, "app", "run", followVibeRunOptions{
		Out: &out, statusFn: poller,
		resultFn: func(result *vibeRunFollowResult) error { return writeVibeJSON(&out, result) },
	})
	if err == nil {
		t.Fatal("FAILED run returned nil")
	}
	var document map[string]any
	if err := json.Unmarshal(out.Bytes(), &document); err != nil {
		t.Fatalf("failure output is not one JSON document: %v\n%s", err, out.String())
	}
	failure, _ := document["failure"].(map[string]any)
	if document["status"] != "FAILED" || failure["shortSummary"] != "build failed" || failure["suggestedFix"] != "fix source" {
		t.Fatalf("failure result = %v", document)
	}
}

func TestVibeLogDownloadExpiry(t *testing.T) {
	for _, tt := range []struct {
		name    string
		expires string
	}{
		{name: "omitted"},
		{name: "zero", expires: "0001-01-01T00:00:00Z"},
		{name: "real", expires: "2027-01-02T03:04:05.123456Z"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := vibeLogsDownload{Status: "success", Expires: tt.expires}
			normalizeVibeLogExpiry(&response)
			var out bytes.Buffer
			writeVibeLogDownload(&out, &response)
			if tt.expires == "" || strings.HasPrefix(tt.expires, "0001-") {
				if response.Expires != "" || strings.Contains(out.String(), "Expires:") {
					t.Fatalf("empty expiry output = %q, response = %q", out.String(), response.Expires)
				}
			} else if response.Expires != tt.expires || !strings.Contains(out.String(), "Expires: "+tt.expires) {
				t.Fatalf("real expiry output = %q, response = %q", out.String(), response.Expires)
			}
		})
	}
}
