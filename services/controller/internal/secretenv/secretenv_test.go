package secretenv

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const reportEnv = "EGRESSLAB_SECRETENV_REPORT"

func TestWithout(t *testing.T) {
	env := []string{
		"PATH=/usr/bin",
		AgentToken + "=agent",
		ControlToken + "=control",
		strings.ToLower(AgentToken) + "=lower",
		"Egresslab_Control_Token=mixed",
		AgentToken,
		AgentToken + "_HINT=kept",
		"=C:=C:\\",
		"HOME=/home/user",
	}

	got := Without(env)
	want := []string{"PATH=/usr/bin", AgentToken + "_HINT=kept", "=C:=C:\\", "HOME=/home/user"}
	if !slices.Equal(got, want) {
		t.Fatalf("want %q, got %q", want, got)
	}
	if got := Without(nil); got == nil || len(got) != 0 {
		t.Fatalf("an empty environment must stay explicit: %#v", got)
	}
}

func TestSafeForChild(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		want bool
	}{
		{"inherited", nil, false},
		{"explicit empty", []string{}, true},
		{"ordinary", []string{"LANG=C"}, true},
		{"agent token", []string{AgentToken + "=test"}, false},
		{"control token", []string{ControlToken + "=test"}, false},
		{"lowercase token", []string{strings.ToLower(AgentToken) + "=test"}, false},
		{"empty token", []string{AgentToken + "="}, false},
		{"bare token name", []string{AgentToken}, false},
		{"unrelated name", []string{AgentToken + "_HINT=ordinary"}, true},
		{"after ordinary entries", []string{"LANG=C", "PATH=/usr/bin", ControlToken + "=test"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SafeForChild(tt.env); got != tt.want {
				t.Fatalf("want %v, got %v", tt.want, got)
			}
		})
	}
}

func TestChildDoesNotSeeSecrets(t *testing.T) {
	t.Setenv(AgentToken, "agent-secret")
	t.Setenv(ControlToken, "control-secret")
	t.Setenv("EGRESSLAB_SECRETENV_KEEP", "kept")

	cmd := exec.Command(os.Args[0], "-test.run=^TestChildReport$")
	cmd.Env = append(Inherited(), reportEnv+"=1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}

	report := "\n" + string(out)
	if strings.Contains(report, "\n"+AgentToken+"=") || strings.Contains(report, "\n"+ControlToken+"=") ||
		!strings.Contains(report, "\nEGRESSLAB_SECRETENV_KEEP=kept") {
		t.Fatal("the child saw a controller secret or lost an ordinary variable")
	}
}

func TestChildReport(t *testing.T) {
	if os.Getenv(reportEnv) != "1" {
		t.Skip("run by TestChildDoesNotSeeSecrets")
	}
	os.Stdout.WriteString(strings.Join(os.Environ(), "\n"))
}
