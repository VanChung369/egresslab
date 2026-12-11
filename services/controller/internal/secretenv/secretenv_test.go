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
