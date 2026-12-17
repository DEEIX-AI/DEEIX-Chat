package builtin

import (
	"bytes"
	"context"
	"io"
	"slices"
	"testing"
)

type recordingWordRunner struct {
	name  string
	args  []string
	stdin io.Reader
}

func (*recordingWordRunner) LookPath(name string) (string, error) {
	return "/usr/bin/" + name, nil
}

func (r *recordingWordRunner) Run(_ context.Context, stdin io.Reader, name string, args ...string) (string, string, error) {
	r.name, r.args, r.stdin = name, args, stdin
	return "中文正文\r\n", "", nil
}

func TestLegacyWordPadsOnlyUnalignedCompoundInput(t *testing.T) {
	doc := make([]byte, 1024)
	copy(doc, "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1")
	copy(doc[26:], []byte{3, 0, 0xfe, 0xff, 9, 0})
	for _, data := range [][]byte{nil, doc[:30], doc, make([]byte, 1025)} {
		if paddedDocInput(data) != nil {
			t.Fatalf("unexpected padding for %d bytes", len(data))
		}
	}
	data := append(doc, "metadata"...)
	original := bytes.Clone(data)
	runner := &recordingWordRunner{}
	extractWordText(t.Context(), "/tmp/sample.doc", data, "application/msword", "sample.doc", runner)
	if runner.stdin == nil || !slices.Equal(runner.args, []string{"-m", "UTF-8.txt", "-"}) {
		t.Fatalf("expected antiword to read padded stdin, got %q", runner.args)
	}
	got, err := io.ReadAll(runner.stdin)
	want := make([]byte, 1536)
	copy(want, original)
	if err != nil || !bytes.Equal(got, want) || !bytes.Equal(data, original) {
		t.Fatalf("incorrect padding: bytes=%d err=%v", len(got), err)
	}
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
