package errlog

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"
)

func TestReport(t *testing.T) {
	var output bytes.Buffer
	log.SetOutput(&output)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(nil) })

	failed := errors.New("pmset failed")
	other := errors.New("system_profiler failed")
	var logger Logger
	for _, err := range []error{failed, failed, failed, other, other, nil, nil, failed} {
		logger.Report(err)
	}

	want := "pmset failed\nsystem_profiler failed\npmset failed\n"
	if got := output.String(); got != want {
		t.Errorf("logged %q, want %q (repeats once, again after a change or recovery)", got, want)
	}
	if strings.Count(output.String(), "\n") != 3 {
		t.Errorf("logged %d lines, want 3", strings.Count(output.String(), "\n"))
	}
}
