package labruntime

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"unicode/utf16"
)

func utf16LE(s string) []byte {
	out := []byte{}
	for _, u := range utf16.Encode([]rune(s)) {
		out = append(out, byte(u), byte(u>>8))
	}

	return out
}

func TestParseLimaList(t *testing.T) {
	out := []byte("egresslab Running\negresslab-b Stopped\nbad/name Running\nsolo\n\n")

	want := []Target{{Name: "egresslab", Running: true}, {Name: "egresslab-b"}}
	if got := parseLimaList(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}

	if got := parseLimaList(nil); got == nil || len(got) != 0 {
		t.Fatalf("empty list: %#v", got)
	}
}

func TestParseWSLNames(t *testing.T) {
	want := []string{"Ubuntu-24.04", "egresslab"}

	for name, out := range map[string][]byte{
		"utf-16 with bom": utf16LE("\uFEFFUbuntu-24.04\r\negresslab\r\n"),
		"utf-16":          utf16LE("Ubuntu-24.04\r\negresslab\r\n"),
		"utf-8":           []byte("Ubuntu-24.04\r\negresslab\r\n"),
		"utf-8 with bom":  []byte("\uFEFFUbuntu-24.04\negresslab"),
	} {
		if got := parseWSLNames(out); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %q", name, got)
		}
	}

	none := utf16LE("Windows Subsystem for Linux has no installed distributions.\r\n")
	if got := parseWSLNames(none); len(got) != 0 {
		t.Fatalf("the message was read as names: %q", got)
	}
}

func TestWSLTargets(t *testing.T) {
	got := wslTargets([]string{"Ubuntu", "egresslab"}, []string{"EGRESSLAB"})

	want := []Target{{Name: "Ubuntu"}, {Name: "egresslab", Running: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestWSLList(t *testing.T) {
	names := utf16LE("Ubuntu\r\negresslab\r\n")
	exited := fmt.Errorf("%w: exit status 1", errWSLExit)
	failed := errors.New("wsl.exe: access denied")

	for name, tc := range map[string]struct {
		list, running   []byte
		listErr, runErr error
		want            []Target
		fails           bool
	}{
		"one running":  {list: names, running: utf16LE("egresslab\r\n"), want: []Target{{Name: "Ubuntu"}, {Name: "egresslab", Running: true}}},
		"none running": {list: names, running: utf16LE("There are no running distributions.\r\n"), runErr: exited, want: []Target{{Name: "Ubuntu"}, {Name: "egresslab"}}},
		"a running read that exits drops its output": {list: names, running: []byte("Failed.\n"), runErr: exited, want: []Target{{Name: "Ubuntu"}, {Name: "egresslab"}}},
		"the list exits":              {list: []byte("Failed.\n"), listErr: exited, fails: true},
		"the list cannot run":         {listErr: failed, fails: true},
		"the running list cannot run": {list: names, runErr: failed, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := wslList(func(args ...string) ([]byte, error) {
				if slices.Contains(args, "--running") {
					return tc.running, tc.runErr
				}

				return tc.list, tc.listErr
			})

			if (err != nil) != tc.fails || (!tc.fails && !reflect.DeepEqual(got, tc.want)) {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}

func TestListTargetsOfOtherKinds(t *testing.T) {
	if got, err := ListTargets(context.Background(), "native"); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("native: %#v %v", got, err)
	}

	if _, err := ListTargets(context.Background(), "remote"); err == nil {
		t.Fatal("remote was listed")
	}
}
