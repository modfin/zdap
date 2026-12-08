package bases

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"github.com/modfin/zdap/internal"
	"github.com/modfin/zdap/internal/jobs"
	"github.com/modfin/zdap/internal/zfs"
)

// baseCreationMutex serializes the part of a base build that touches the pool:
// dataset creation, the restore itself and the snapshot. Only one base is ever
// built at a time.
var baseCreationMutex sync.Mutex

// retrievalMutex serializes retrieval scripts against each other. Retrieval
// deliberately does not run under baseCreationMutex: a download touches neither
// the pool's datasets nor docker, and holding the global lock for its whole
// duration left the pool idle for minutes on every job. Downloads still go one
// at a time, so a batch of crons firing together cannot stampede the network or
// the staging area they all write into.
var retrievalMutex sync.Mutex

// prefetchDepth bounds how far retrieval may run ahead of restore. Retrieval is
// far quicker than a restore, so without a bound every resource in a batch would
// pull its dump to disk while the first one was still restoring. Two slots give
// exactly one job of lookahead: one restoring, one retrieving behind it.
const prefetchDepth = 2

var prefetchSlots = make(chan struct{}, prefetchDepth)

// runScript is a package variable so that tests can stand in for the real
// retrieval and creation scripts.
//
// Both of a script's streams go to the job's log as well, line by line, so the
// controller can show what each restore printed. Stdout is also returned: the
// retrieval script prints the downloaded file's name on it. Stderr still goes
// to zdapd's own stderr too, as it always has, for the journal.
var runScript = func(ctx context.Context, script string, args ...string) (string, error) {
	t := jobs.FromContext(ctx)
	jobOut, jobErr, done := t.Script(script)
	defer done()

	cmd := exec.Command(script, args...)
	var out bytes.Buffer
	cmd.Stdout = io.MultiWriter(&out, jobOut)
	cmd.Stderr = io.MultiWriter(os.Stderr, jobErr)
	err := cmd.Run()
	if err != nil {
		t.Note("%s failed: %v", filepath.Base(script), err)
	}
	return out.String(), err
}

// say prints a progress message and adds it to the job's log.
func say(ctx context.Context, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	fmt.Println(msg)
	jobs.FromContext(ctx).Note("%s", msg)
}

// retrieve runs the resource's retrieval script, serialized against other
// retrievals but not against a restore that is already running.
func retrieve(ctx context.Context, resourcePath string, r internal.Resource) (string, error) {
	retrievalMutex.Lock()
	defer retrievalMutex.Unlock()

	jobs.FromContext(ctx).Stage("download")
	say(ctx, "Retrieving data for %s", r.Name)
	return runScript(ctx, filepath.Join(resourcePath, r.Retrieval))
}

// CreateBaseAndSnap restores a resource into a new base dataset and snapshots
// it, returning the name of the base it created so the caller can replicate it.
//
// When ctx carries a job, its stages, its base and its scripts' output are
// recorded on it.
//
// r is taken by value on purpose: this runs for as long as the restore takes,
// and a resource file may be reloaded while it does. The job keeps the
// configuration it started with, so a reload can neither change the image,
// the scripts nor the ZFS properties underneath a restore that is already
// running.
func CreateBaseAndSnap(ctx context.Context, resourcePath string, r internal.Resource, docker *client.Client, z *zfs.ZFS, snapCompletedCallback func()) (string, error) {
	job := jobs.FromContext(ctx)

	// Resolved first of all: an invalid bind should fail the job before it
	// downloads anything or creates a dataset, and a retrieval script may write
	// straight into a bind source directory that this creates.
	extraMounts, err := restoreMounts(r)
	if err != nil {
		return "", err
	}

	// Held for the whole job, so the number of resources that have downloaded a
	// dump but not yet restored it stays bounded.
	job.Stage("wait_download")
	prefetchSlots <- struct{}{}
	defer func() { <-prefetchSlots }()

	file, err := retrieve(ctx, resourcePath, r)
	if err != nil {
		return "", err
	}

	// Before the lock, like the download: a pull touches neither the pool nor
	// a running restore, and failing here leaves no dataset behind.
	job.Stage("image")
	if err := EnsureImage(context.Background(), docker, r.Docker.Image); err != nil {
		return "", err
	}

	job.Stage("wait_restore")
	baseCreationMutex.Lock()
	defer baseCreationMutex.Unlock()
	job.Stage("restore")

	// Timed from here rather than from the top of the job, so that a base
	// dataset's creation timestamp marks the start of the restore and not the
	// start of a download that may have finished long before the lock came free.
	t := time.Now()
	name := z.NewDatasetBaseName(r.Name, t)

	path, err := z.CreateDataset(name, r.Name, t, zfs.Runtime{Image: r.Docker.Image, Volume: r.Docker.Volume}, r.BaseZfsProperties())
	if err != nil {
		return "", err
	}
	job.SetDataset(name)

	// Docker calls are not bound to the job's context: a restore is not
	// cancelled half way, which would leave a container on the base.
	dctx := context.Background()
	resp, err := docker.ContainerCreate(dctx, client.ContainerCreateOptions{
		Config: &container.Config{
			Image:       r.Docker.Image,
			Entrypoint:  r.BaseEntrypoint(),
			Cmd:         r.BaseCmd(),
			Env:         r.BaseEnv(),
			Tty:         false,
			Healthcheck: baseHealthcheck(r.Docker.Healthcheck),
		},
		HostConfig: &container.HostConfig{
			RestartPolicy: container.RestartPolicy{
				Name:              "unless-stopped",
				MaximumRetryCount: 0,
			},
			ShmSize: r.Docker.Shm,
			Mounts: append([]mount.Mount{
				{
					Type:   mount.TypeBind,
					Source: path,
					Target: r.Docker.Volume,
				},
			}, extraMounts...),
		},
		Name: name,
	})
	if err != nil {
		return "", err
	}

	// Ignore ContainerStartResult since it currently is an empty struct
	_, err = docker.ContainerStart(dctx, resp.ID, client.ContainerStartOptions{})
	if err != nil {
		return "", err
	}

	say(ctx, "Waiting for container %s to become healthy", name)
	for {
		t, err := docker.ContainerInspect(context.Background(), resp.ID, client.ContainerInspectOptions{})
		if err != nil {
			return "", err
		}
		if t.Container.State != nil && t.Container.State.Health != nil && t.Container.State.Health.Status == container.Healthy {
			break
		}
		time.Sleep(time.Second)
	}
	say(ctx, "Container %s is healthy", name)

	say(ctx, "Creating %s database...", name)
	_, err = runScript(ctx, filepath.Join(resourcePath, r.Creation), file, name)
	if err != nil {
		return "", err
	}

	say(ctx, "Container %s is being stopped", name)
	err = stopBaseContainer(docker, resp.ID, name)
	if err != nil {
		return "", err
	}

	err = removeContainer(docker, resp.ID)
	if err != nil {
		return "", err
	}

	job.Stage("snapshot")
	err = z.SnapDataset(name, r.Name, t)
	if err != nil {
		return "", err
	}
	// Not a reason to fail the build: the base is done, only the figure is
	// missing.
	if size, err := z.Size(ctx, name); err != nil {
		say(ctx, "%v", err)
	} else {
		job.SetSize(size)
	}
	if snapCompletedCallback != nil {
		snapCompletedCallback()
	}

	say(ctx, "Database %s restore done", name)
	return name, err
}

// restoreMounts parses restore_params.binds ("<host-path>:<container-path>[:ro|rw]") into bind mounts,
// creating any host directories that don't exist yet
func restoreMounts(r internal.Resource) ([]mount.Mount, error) {
	var mounts []mount.Mount
	for _, b := range r.RestoreParams.Binds {
		parts := strings.Split(b, ":")

		readOnly := false
		if len(parts) == 3 {
			switch parts[2] {
			case "ro":
				readOnly = true
			case "rw":
			default:
				return nil, fmt.Errorf("resource %s: invalid bind %q, unknown mode %q (expected ro or rw)", r.Name, b, parts[2])
			}
			parts = parts[:2]
		}
		if len(parts) != 2 || !filepath.IsAbs(parts[0]) || !filepath.IsAbs(parts[1]) {
			return nil, fmt.Errorf("resource %s: invalid bind %q, expected <abs-host-path>:<abs-container-path>[:ro]", r.Name, b)
		}
		source, target := parts[0], parts[1]

		if filepath.Clean(target) == filepath.Clean(r.Docker.Volume) {
			return nil, fmt.Errorf("resource %s: bind %q collides with docker.volume", r.Name, b)
		}
		if err := ensureDir(source); err != nil {
			return nil, fmt.Errorf("resource %s: could not create bind source %s: %w", r.Name, source, err)
		}

		mounts = append(mounts, mount.Mount{
			Type:     mount.TypeBind,
			Source:   source,
			Target:   target,
			ReadOnly: readOnly,
		})
	}
	return mounts, nil
}

// ensureDir creates path if it is missing, writable for everyone so that the non-root user inside the container can use it
func ensureDir(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(path, 0o777); err != nil {
		return err
	}
	// MkdirAll is subject to the umask, so the leaf directory is chmod'ed explicitly
	return os.Chmod(path, 0o777)
}

const networkName = "zdap_proxy_net"

func findNetwork(cli *client.Client) (*network.Summary, error) {
	networks, err := cli.NetworkList(context.Background(), client.NetworkListOptions{})
	if err != nil {
		return nil, err
	}
	for _, n := range networks.Items {
		if n.Name == networkName {
			return &n, nil
		}
	}
	return nil, nil
}

// imageClient is the part of the docker client EnsureImage uses.
type imageClient interface {
	ImageInspect(ctx context.Context, image string, opts ...client.ImageInspectOption) (client.ImageInspectResult, error)
	ImagePull(ctx context.Context, ref string, opts client.ImagePullOptions) (client.ImagePullResponse, error)
}

// EnsureImage pulls a database image unless the docker host already has it.
//
// A clone runs the image its base was restored with, which can be one the
// resource file has moved on from -- and long enough ago for it to have been
// pruned. A host that receives bases over replication may never have run it at
// all.
//
// It waits for the whole pull and fails on an error reported inside the pull
// stream, which reading the stream to the end does not: a pull that is denied
// or names a missing tag still answers 200 and says so in the body.
func EnsureImage(ctx context.Context, docker imageClient, image string) error {
	if image == "" {
		return errors.New("no image to run")
	}
	_, err := docker.ImageInspect(ctx, image)
	if err == nil {
		return nil
	}
	if !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("could not look up image %s: %w", image, err)
	}

	fmt.Println("Pulling image", image)
	resp, err := docker.ImagePull(ctx, image, client.ImagePullOptions{})
	if err != nil {
		return fmt.Errorf("could not pull image %s: %w", image, err)
	}
	if err := resp.Wait(ctx); err != nil {
		return fmt.Errorf("could not pull image %s: %w", image, err)
	}
	fmt.Println("Pulled image", image)
	return nil
}

func EnsureNetwork(cli *client.Client) (*network.Summary, error) {

	net, err := findNetwork(cli)
	if err != nil {
		return nil, err
	}
	if net != nil {
		return net, nil
	}

	fmt.Println("Creating network", networkName)
	_, err = cli.NetworkCreate(context.Background(), networkName, client.NetworkCreateOptions{
		Attachable: true,
	})

	if err != nil {
		return nil, err
	}

	return findNetwork(cli)
}

func DestroyClone(cloneName string, docker *client.Client, z *zfs.ZFS) error {

	fmt.Println("Destroying clone", cloneName)

	cs, err := docker.ContainerList(context.Background(), client.ContainerListOptions{All: true})
	if err != nil {
		return err
	}
	for _, c := range cs.Items {
		for _, name := range c.Names {
			if strings.HasPrefix(name, "/"+cloneName) {
				if c.State == "running" {
					fmt.Println(" - Killing", name)
					d := 0
					_, err = stopContainer(docker, c.ID, d)
					if err != nil {
						return err
					}
				}
				fmt.Println(" - Removing", name)
				err = removeContainer(docker, c.ID)
				if err != nil {
					return err
				}
			}
		}

	}

	return z.Destroy(cloneName)
}

// restoreContainer is the part of the docker client that retiring a restore
// container needs, so tests can stand in for it.
type restoreContainer interface {
	containerStopper
	ContainerInspect(ctx context.Context, id string, options client.ContainerInspectOptions) (client.ContainerInspectResult, error)
	ContainerRemove(ctx context.Context, id string, options client.ContainerRemoveOptions) (client.ContainerRemoveResult, error)
}

// RetireRestoreContainer stops and removes the container a base was restored
// in, for a base that is being snapshotted after its restore failed and was
// finished by hand. The container is named after the base, and a failed
// restore leaves it running.
//
// The stop is held to the same standard as at the end of a restore: a
// database that does not shut down cleanly is refused, and the container is
// left for inspection. A base whose container is already gone has nothing to
// retire.
func RetireRestoreContainer(docker restoreContainer, base string) error {
	ctx := context.Background()
	if _, err := docker.ContainerInspect(ctx, base, client.ContainerInspectOptions{}); err != nil {
		if cerrdefs.IsNotFound(err) {
			return nil
		}
		return err
	}
	fmt.Println("Container", base, "is being stopped")
	if err := stopBaseContainer(docker, base, base); err != nil {
		return err
	}
	_, err := docker.ContainerRemove(ctx, base, client.ContainerRemoveOptions{Force: true})
	return err
}

func removeContainer(docker *client.Client, id string) error {
	_, err := docker.ContainerRemove(context.Background(), id, client.ContainerRemoveOptions{Force: true})
	return err
}

// baseHealthcheck is the healthcheck for a restore container. zdapd only
// needs it once, to know when the database has started, so it probes every
// second during the start period and then only once a day.
//
// Probing for the whole life of the container would keep connecting while the
// database shuts down, and a probe that lands during the shutdown checkpoint
// and exits with code 2 is treated as a crash by PostgreSQL 10: the shutdown is
// aborted and the base refused. The first successful probe ends the start
// period, so after that nothing connects until the daily probe, long after the
// restore is done.
//
// The start period is generous because a probe that fails after it is not
// retried for a day, and the wait for a healthy container has no timeout.
func baseHealthcheck(test string) *container.HealthConfig {
	return &container.HealthConfig{
		Test:          []string{"CMD-SHELL", test},
		StartPeriod:   30 * time.Minute,
		StartInterval: 1 * time.Second,
		Interval:      24 * time.Hour,
		Timeout:       1 * time.Second,
		Retries:       1,
	}
}

// baseStopTimeout is how long a restore container gets to shut down before
// docker kills it. PostgreSQL writes its shutdown checkpoint in that time, and a
// restore that runs with checkpoints pushed out (checkpoint_timeout and
// max_wal_size in restore_params) leaves that checkpoint everything it wrote.
// A container killed part way through it leaves WAL that every clone would
// have to replay, which is why the base is then refused.
const baseStopTimeout = 15 * time.Minute

// containerStopper is the part of the docker client that stopping a container
// needs, so tests can stand in for it.
type containerStopper interface {
	ContainerStop(ctx context.Context, id string, options client.ContainerStopOptions) (client.ContainerStopResult, error)
	ContainerWait(ctx context.Context, id string, options client.ContainerWaitOptions) client.ContainerWaitResult
}

// stopBaseContainer stops the container a base was restored in and refuses a
// stop that did not end in a clean exit. A database that was killed instead of
// shut down is not a base: snapshotting it would hand every clone, and every
// peer it is replicated to, a crash recovery, or worse. The container and the
// dataset are left behind for inspection, as for any other failed restore.
func stopBaseContainer(docker containerStopper, id, name string) error {
	code, err := stopContainer(docker, id, int(baseStopTimeout/time.Second))
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("restore container %s exited with code %d when stopped (grace period %s), so its database did not shut down cleanly; %s was not snapshotted",
			name, code, baseStopTimeout, name)
	}
	return nil
}

// stopContainer stops a container, giving it timeout seconds after the stop
// signal before docker kills it, and returns the code it exited with. A stop
// that escalates to SIGKILL is still a stopped container (exit code 137), so it
// is up to the caller whether that code matters: it does not when destroying a
// clone, and it does for a base.
func stopContainer(docker containerStopper, id string, timeout int) (int64, error) {
	// Ignore ContainerStopResult since it currently is an empty struct
	_, err := docker.ContainerStop(context.Background(), id, client.ContainerStopOptions{Timeout: &timeout})
	if err != nil {
		return 0, err
	}
	w := docker.ContainerWait(context.Background(), id, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case wr := <-w.Result:
		if wr.Error != nil {
			return 0, fmt.Errorf("stopContainer error: %s", wr.Error.Message)
		}
		return wr.StatusCode, nil
	case err = <-w.Error:
		if err != nil {
			return 0, fmt.Errorf("stopContainer: %w", err)
		}
	}
	return 0, nil
}
