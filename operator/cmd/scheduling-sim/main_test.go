package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var fixtureDir = filepath.Join("..", "..", "internal", "simulation", "testdata", "fixtures")

const formatFlag = "-format"

func fixture(name string) string {
	return filepath.Join(fixtureDir, name+".json")
}

// failingFixture is valid, but GPU-0 really scores 70.625, not 71.
const failingFixture = `{
  "name": "failing",
  "evaluatedAt": "2026-10-29T12:00:00Z",
  "request": {"maxTemperatureCelsius": 80, "maxUtilizationPercent": 90, "maxTelemetryAge": "2m"},
  "nodes": [{"name": "node-a", "gpus": [
    {"uuid": "GPU-0",
     "temperatureCelsius": {"value": 41, "age": "15s"},
     "utilizationPercent": {"value": 20, "age": "15s"},
     "expect": {"score": 71}}
  ]}],
  "expect": {"found": true, "selectedNode": "node-a", "selectedGPU": "GPU-0", "score": 71}
}`

func TestRun(t *testing.T) {
	failing := filepath.Join(t.TempDir(), "failing.json")
	if err := os.WriteFile(failing, []byte(failingFixture), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout []string
		wantStderr string
	}{
		{
			name:     "single fixture passes",
			args:     []string{fixture("single-node")},
			wantCode: exitPass,
			wantStdout: []string{
				"Fixture:   single-node",
				"Selected kind-worker/GPU-2 with score 50.500",
				"Expectations: PASS",
			},
		},
		{
			name:     "several fixtures",
			args:     []string{fixture("empty-cluster"), fixture("lexical-tie")},
			wantCode: exitPass,
			wantStdout: []string{
				"Expectations: PASS\n\nFixture:   lexical-tie",
			},
		},
		{
			name:       "expectation mismatch",
			args:       []string{fixture("single-node"), failing},
			wantCode:   exitFail,
			wantStdout: []string{"Expectations: FAIL (3)", "Fixture:   single-node"},
		},
		{
			name:       "no arguments",
			args:       nil,
			wantCode:   exitError,
			wantStderr: "usage: scheduling-sim",
		},
		{
			name:       "unknown format",
			args:       []string{formatFlag, "yaml", fixture("single-node")},
			wantCode:   exitError,
			wantStderr: `unknown format "yaml"`,
		},
		{
			name:       "unknown flag",
			args:       []string{"-verbose"},
			wantCode:   exitError,
			wantStderr: "flag provided but not defined",
		},
		{
			name:       "help",
			args:       []string{"-h"},
			wantCode:   exitPass,
			wantStderr: "usage: scheduling-sim",
		},
		{
			name:       "missing file",
			args:       []string{fixture("does-not-exist")},
			wantCode:   exitError,
			wantStderr: "failed to open fixture",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)

			if code != tt.wantCode {
				t.Fatalf("run() = %d, want %d\nstdout:\n%s\nstderr:\n%s",
					code, tt.wantCode, stdout.String(), stderr.String())
			}
			for _, want := range tt.wantStdout {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("stdout does not contain %q:\n%s", want, stdout.String())
				}
			}
			if !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Errorf("stderr does not contain %q:\n%s", tt.wantStderr, stderr.String())
			}
		})
	}
}

func TestRunJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(
		[]string{formatFlag, "json", fixture("hotspot-rack"), fixture("heat-wave-no-eligible")},
		&stdout,
		&stderr,
	)
	if code != exitPass {
		t.Fatalf("run() = %d, stderr:\n%s", code, stderr.String())
	}

	// One JSON object per fixture, concatenated.
	type report struct {
		Fixture     string `json:"fixture"`
		Found       bool   `json:"found"`
		Expectation struct {
			Passed bool `json:"passed"`
		} `json:"expectation"`
	}
	dec := json.NewDecoder(&stdout)
	var got []report
	for {
		var r report
		if err := dec.Decode(&r); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("invalid JSON output: %v", err)
		}
		got = append(got, r)
	}

	if len(got) != 2 ||
		got[0].Fixture != "hotspot-rack" || !got[0].Found || !got[0].Expectation.Passed ||
		got[1].Fixture != "heat-wave-no-eligible" || got[1].Found || !got[1].Expectation.Passed {
		t.Fatalf("JSON reports = %+v", got)
	}
}

func TestRunLog(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(
		[]string{formatFlag, "log", fixture("hotspot-rack"), fixture("telemetry-outage")},
		&stdout,
		&stderr,
	)
	if code != exitPass {
		t.Fatalf("run() = %d, stderr:\n%s", code, stderr.String())
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d log lines, want 2:\n%s", len(lines), stdout.String())
	}

	var first, second map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatal(err)
	}
	if _, ok := first["time"]; ok {
		t.Fatalf("log line must not contain a time field: %s", lines[0])
	}
	if first["msg"] != "GPU scheduling decision" || first["selectedGPU"] != "GPU-c2-0" ||
		first["expectationPassed"] != true {
		t.Fatalf("first line = %v", first)
	}
	if second["found"] != false || second["noSelectionCause"] != "TelemetryUnavailable" {
		t.Fatalf("second line = %v", second)
	}
}
