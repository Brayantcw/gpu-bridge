package main

import (
	"bytes"
	"testing"
	"time"

	modal "github.com/modal-labs/modal-client/go"
)

func TestTracebackFragments(t *testing.T) {
	var out bytes.Buffer
	w := logWriter{dest: &out, timestamps: true}
	for _, msg := range []string{"  import ", "torch\nValueError: bad input\n"} {
		entry := modal.LogEntry{Timestamp: time.Unix(0, 0), Source: modal.LogSourceStderr, Message: msg}
		if err := w.write(entry); err != nil {
			t.Fatal(err)
		}
	}
	const prefix = "1970-01-01T00:00:00Z [stderr] "
	if out.String() != prefix+"  import torch\n"+prefix+"ValueError: bad input\n" {
		t.Errorf("broken traceback: %q", out.String())
	}
}
