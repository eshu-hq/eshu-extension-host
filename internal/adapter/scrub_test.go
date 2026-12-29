// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package adapter

import (
	"context"
	"encoding/json"
	"testing"
)

func TestProcessRunnerScrubsEnvExactMatch(t *testing.T) {
	t.Setenv("ESHU_GITHUB_APP_ID", "secret-app-id")
	t.Setenv("ESHU_GITHUB_APP_PRIVATE_KEY", "secret-pem-body")
	t.Setenv("ESHU_GITHUB_APP_INSTALLATIONS", `{"s1":1}`)
	t.Setenv("ESHU_GITHUB_APP_ID_EXTRA", "keep-prefix-lookalike")
	t.Setenv("ESHU_OTHER_VAR", "keep-unrelated")

	script := `printf '{"app_id":"%s","key":"%s","inst":"%s","extra":"%s","other":"%s"}' ` +
		`"$ESHU_GITHUB_APP_ID" "$ESHU_GITHUB_APP_PRIVATE_KEY" "$ESHU_GITHUB_APP_INSTALLATIONS" ` +
		`"$ESHU_GITHUB_APP_ID_EXTRA" "$ESHU_OTHER_VAR"`

	r := ProcessRunner{
		Path: "sh",
		Args: []string{"-c", script},
		ScrubEnv: []string{
			"ESHU_GITHUB_APP_ID",
			"ESHU_GITHUB_APP_PRIVATE_KEY",
			"ESHU_GITHUB_APP_INSTALLATIONS",
			"   ",
		},
	}
	raw, err := r.RunCollector(context.Background(), []byte(`{}`))
	if err != nil {
		t.Fatalf("RunCollector: %v", err)
	}
	var got map[string]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal child output: %v", err)
	}
	if got["app_id"] != "" || got["key"] != "" || got["inst"] != "" {
		t.Fatalf("scrubbed vars leaked to child: %+v", got)
	}
	if got["extra"] != "keep-prefix-lookalike" || got["other"] != "keep-unrelated" {
		t.Fatalf("unrelated or lookalike vars were over-scrubbed: %+v", got)
	}
}

func TestScrubbedEnvironBlankOnlyKeepsSlice(t *testing.T) {
	in := []string{"A=1", "B=2"}
	got := scrubbedEnviron(in, []string{"", "  "})
	if len(got) != 2 || got[0] != "A=1" || got[1] != "B=2" {
		t.Fatalf("scrubbedEnviron = %v, want %v", got, in)
	}
}
