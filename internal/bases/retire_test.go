package bases

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

// fakeRestoreContainer is a restore container that is there, or not, and
// records what was done to it.
type fakeRestoreContainer struct {
	fakeStopper
	inspectErr error

	calls []string
}

func (f *fakeRestoreContainer) ContainerInspect(_ context.Context, id string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
	f.calls = append(f.calls, "inspect "+id)
	return client.ContainerInspectResult{}, f.inspectErr
}

func (f *fakeRestoreContainer) ContainerStop(ctx context.Context, id string, opts client.ContainerStopOptions) (client.ContainerStopResult, error) {
	f.calls = append(f.calls, "stop "+id)
	return f.fakeStopper.ContainerStop(ctx, id, opts)
}

func (f *fakeRestoreContainer) ContainerRemove(_ context.Context, id string, opts client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
	f.calls = append(f.calls, "remove "+id)
	return client.ContainerRemoveResult{}, nil
}

const failedBase = "zdap-postgres-shop-base-2026-11-22T04.00.00"

func TestRetireRestoreContainerStopsThenRemoves(t *testing.T) {
	f := &fakeRestoreContainer{}
	if err := RetireRestoreContainer(f, failedBase); err != nil {
		t.Fatal(err)
	}
	want := []string{"inspect " + failedBase, "stop " + failedBase, "remove " + failedBase}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %q, want %q", f.calls, want)
	}
	// The database gets the full grace period for its shutdown checkpoint.
	if f.timeout == nil || *f.timeout != int(baseStopTimeout.Seconds()) {
		t.Errorf("stop timeout = %v, want %v", f.timeout, baseStopTimeout)
	}
}

func TestRetireRestoreContainerWithNoContainer(t *testing.T) {
	f := &fakeRestoreContainer{inspectErr: cerrdefs.ErrNotFound.WithMessage("No such container: " + failedBase)}
	if err := RetireRestoreContainer(f, failedBase); err != nil {
		t.Fatalf("err = %v, want nil when the container is already gone", err)
	}
	if len(f.calls) != 1 {
		t.Errorf("calls = %q, want only the inspect", f.calls)
	}
}

// A database that does not shut down cleanly is not a base, and its container
// is what someone would look at to find out why.
func TestRetireRestoreContainerKeepsAnUncleanContainer(t *testing.T) {
	f := &fakeRestoreContainer{fakeStopper: fakeStopper{exitCode: 137}}
	err := RetireRestoreContainer(f, failedBase)
	if err == nil {
		t.Fatal("want an error for a database that was killed")
	}
	if !strings.Contains(err.Error(), "code 137") {
		t.Errorf("error = %v, want the exit code", err)
	}
	if slices.Contains(f.calls, "remove "+failedBase) {
		t.Errorf("calls = %q, want the container left in place", f.calls)
	}
}

func TestRetireRestoreContainerReportsOtherInspectErrors(t *testing.T) {
	f := &fakeRestoreContainer{inspectErr: errors.New("Cannot connect to the Docker daemon")}
	if err := RetireRestoreContainer(f, failedBase); err == nil {
		t.Fatal("want the docker error")
	}
	if len(f.calls) != 1 {
		t.Errorf("calls = %q, want nothing after a failed inspect", f.calls)
	}
}
