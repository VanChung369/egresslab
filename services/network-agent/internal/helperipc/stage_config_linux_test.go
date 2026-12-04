//go:build linux

package helperipc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperauth"
)

func TestStageConfigIPC(t *testing.T) {
	requireUnprivileged(t)

	v, mint := stageSigner(t)
	labs := NewLabLifecycle(&fakeLifecycleBackend{})
	stager := &fakeStager{}

	options := ServerOptions{
		Labs:        labs,
		Verifier:    v,
		ReadStage:   func(string) (StageInfo, error) { return StageInfo{}, ErrStageNotFound },
		StageConfig: stager.stage,
	}

	socket := serveWith(t, func(ctx context.Context, listener *net.UnixListener) error {
		return ServeWith(ctx, listener, uint32(os.Getuid()), options)
	})

	ctx := context.Background()
	config := []byte("[Interface]\nPrivateKey = c2VjcmV0LWtleS1tYXRlcmlhbC1uZXZlci1lY2hvZWQ=\n")
	req := stageRequest(lifecycleProfile, config, mint)

	resp, err := StageWireGuardConfig(ctx, socket, lifecycleProfile, config, *req.Capability)
	if err != nil || resp.Stage == nil || resp.Stage.StageID != testStageID || resp.NetworkReady || string(stager.config) != string(config) {
		t.Fatalf("stage: %+v %v", resp, err)
	}

	encoded := base64.StdEncoding.EncodeToString(config)

	if raw, _ := json.Marshal(resp); strings.Contains(string(raw), encoded[:16]) {
		t.Fatal("the response carries the config")
	}

	stager.err = ErrConfigRefused
	refused := stageRequest(lifecycleProfile, config, mint)

	_, err = StageWireGuardConfig(ctx, socket, lifecycleProfile, config, *refused.Capability)
	if ErrorCode(err) != CodeConfigInvalid || err.Error() != labMessages[CodeConfigInvalid] {
		t.Fatalf("refused config: %v", err)
	}

	ping := Request{Version: Version, Operation: OpPing, Config: config}
	if resp := rawRequest(t, socket, ping); resp.OK || resp.Code != CodeInvalidRequest {
		t.Fatalf("config accepted on Ping: %+v", resp)
	}

	create := helperauth.Intent{Operation: helperauth.OpCreateLab, ProfileID: lifecycleProfile}
	withConfig := Request{Version: Version, Operation: create.Operation, Intent: &create, Capability: mint(create), Config: config}

	if resp := rawRequest(t, socket, withConfig); resp.OK || resp.Code != CodeInvalidRequest || resp.Lab != nil {
		t.Fatalf("config accepted on CreateLab: %+v", resp)
	}

	if _, exists := labs.labs.get(lifecycleProfile); exists {
		t.Fatal("a lab was created")
	}
}

func TestStageConfigDisabled(t *testing.T) {
	requireUnprivileged(t)

	v, mint := stageSigner(t)
	labs := NewLabLifecycle(&fakeLifecycleBackend{})
	readStage := func(string) (StageInfo, error) { return StageInfo{}, ErrStageNotFound }

	socket := serveWith(t, func(ctx context.Context, listener *net.UnixListener) error {
		return ServeWith(ctx, listener, uint32(os.Getuid()), ServerOptions{Labs: labs, Verifier: v, ReadStage: readStage})
	})

	config := []byte("[Interface]\n")
	req := stageRequest(lifecycleProfile, config, mint)

	if _, err := StageWireGuardConfig(context.Background(), socket, lifecycleProfile, config, *req.Capability); ErrorCode(err) != CodeOperationDisabled {
		t.Fatalf("staging without a stager: %v", err)
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: t.TempDir() + "/s.sock", Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })

	err = ServeWith(context.Background(), listener, uint32(os.Getuid()), ServerOptions{Labs: labs, Verifier: v,
		StageConfig: (&fakeStager{}).stage})
	if err == nil {
		t.Fatal("staging served without the managed vault")
	}
}
