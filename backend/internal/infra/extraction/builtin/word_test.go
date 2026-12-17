package builtin

import (
	"context"
	"slices"
	"testing"
)

type recordingWordRunner struct {
	name string
	args []string
}

func (*recordingWordRunner) LookPath(name string) (string, error) {
	return "/usr/bin/" + name, nil
}

func (r *recordingWordRunner) Run(_ context.Context, name string, args ...string) (string, string, error) {
	r.name, r.args = name, args
	return "中文正文\r\n", "", nil
}

func TestLegacyWordRequestsUTF8(t *testing.T) {
	const path = "/tmp/legacy document.doc"
	runner := &recordingWordRunner{}
	result := extractWordText(t.Context(), path, nil, "application/msword", "legacy document.doc", runner)
	if runner.name != "/usr/bin/antiword" || !slices.Equal(runner.args, []string{"-m", "UTF-8.txt", path}) {
		t.Fatalf("unexpected command: %s %q", runner.name, runner.args)
	}
	if result.Engine != "builtin_doc" || result.Text != "中文正文" {
		t.Fatalf("unexpected DOC result: %+v", result)
	}
}
