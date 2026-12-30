package child_test

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"grove/internal/briefing"
	"grove/internal/child"
	"grove/internal/lima"
	"grove/internal/message"
	"grove/internal/runner"
	"grove/internal/server"
)

const (
	testRole = "researcher"
	testTask = "measure how fast it spreads"
	testGoal = "a number with an error range"

	firstChild  = "researcher-1"
	secondChild = "researcher-2"
)

var errBroken = errors.New("broken on purpose")

// fakeVMs stands in for Lima. Starting a fake VM runs the real runner in a
// goroutine, so these tests cover the hub and the runner together.
type fakeVMs struct {
	mu       sync.Mutex
	running  map[string]context.CancelFunc
	folders  map[string]string
	cloneErr error
	startErr error
	noRunner bool
}

func (f *fakeVMs) Exists(_ context.Context, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.folders[name]
	return ok, nil
}

func (f *fakeVMs) Clone(_ context.Context, _, name string, _ lima.Size, mount lima.Mount) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.folders[name] = mount.Location // a failed clone can leave part of a VM behind
	return f.cloneErr
}

func (f *fakeVMs) Start(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil || f.noRunner {
		return f.startErr
	}
	ctx, cancel := context.WithCancel(context.Background())
	f.running[name] = cancel
	go runner.Run(ctx, f.folders[name])
	return nil
}

func (f *fakeVMs) Delete(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.crash(name)
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.folders, name)
	return nil
}

// crash stops the runner without telling the hub.
func (f *fakeVMs) crash(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if cancel, ok := f.running[name]; ok {
		cancel()
		delete(f.running, name)
	}
}

type hub struct {
	*child.Manager
	vms     *fakeVMs
	crashed chan string
}

func newHub(t *testing.T, change func(*child.Options)) hub {
	t.Helper()
	dir := t.TempDir()
	rulesPath, rolesDir := filepath.Join(dir, "rules.md"), filepath.Join(dir, "roles")
	must(t, os.Mkdir(rolesDir, 0o700))
	must(t, os.WriteFile(rulesPath, []byte("rules"), 0o600))
	must(t, os.WriteFile(filepath.Join(rolesDir, testRole+".md"), []byte("role"), 0o600))

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { listener.Close() })

	h := hub{
		vms:     &fakeVMs{running: map[string]context.CancelFunc{}, folders: map[string]string{}},
		crashed: make(chan string, 1),
	}
	options := child.Options{
		VMs:         h.vms,
		ChildrenDir: filepath.Join(dir, "children"),
		RulesPath:   rulesPath,
		RolesDir:    rolesDir,
		HubAddress:  listener.Addr().String(),
		CreateLimit: 5 * time.Second,
		OnCrash:     func(name string, _ error) { h.crashed <- name },
	}
	if change != nil {
		change(&options)
	}
	h.Manager, err = child.NewManager(options)
	must(t, err)
	go server.Serve(listener, h.Manager)
	return h
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (h hub) create(t *testing.T) string {
	t.Helper()
	name, err := h.Create(t.Context(), testRole, testTask, testGoal)
	must(t, err)
	return name
}

func (h hub) requireNothingLeft(t *testing.T) {
	t.Helper()
	folders, err := os.ReadDir(h.ChildrenDir)
	must(t, err)
	h.vms.mu.Lock()
	defer h.vms.mu.Unlock()
	if len(folders) != 0 || len(h.vms.folders) != 0 {
		t.Fatalf("left behind: folders %v, VMs %v", folders, h.vms.folders)
	}
}

func (h hub) requireState(t *testing.T, name string, want child.State) {
	t.Helper()
	for _, c := range h.List() {
		if c.Name == name {
			if c.State != want {
				t.Fatalf("%s is %s, want %s", name, c.State, want)
			}
			return
		}
	}
	t.Fatalf("no child %s", name)
}

func TestCreateReturnsWhenRunnerIsReady(t *testing.T) {
	h := newHub(t, nil)
	name := h.create(t)
	h.requireState(t, name, child.Working)

	b, err := briefing.Read(h.vms.folders["grove-"+name])
	must(t, err)
	if b.Task != testTask || b.Goal != testGoal || b.Config.Name != name {
		t.Fatalf("briefing = %+v", b)
	}
}

func TestFailedCreateLeavesNothingBehind(t *testing.T) {
	for step, test := range map[string]struct {
		change func(*child.Options)
		want   error
	}{
		"clone":        {func(o *child.Options) { o.VMs.(*fakeVMs).cloneErr = errBroken }, errBroken},
		"start":        {func(o *child.Options) { o.VMs.(*fakeVMs).startErr = errBroken }, errBroken},
		"never ready":  {func(o *child.Options) { o.VMs.(*fakeVMs).noRunner = true; o.CreateLimit = 50 * time.Millisecond }, context.DeadlineExceeded},
		"unknown role": {func(o *child.Options) { must(t, os.Remove(filepath.Join(o.RolesDir, testRole+".md"))) }, child.ErrUnknownRole},
	} {
		t.Run(step, func(t *testing.T) {
			h := newHub(t, test.change)
			if _, err := h.Create(t.Context(), testRole, testTask, testGoal); !errors.Is(err, test.want) {
				t.Fatalf("err = %v, want %v", err, test.want)
			}
			h.requireNothingLeft(t)
		})
	}
}

func TestKillWhileCreating(t *testing.T) {
	h := newHub(t, func(o *child.Options) { o.VMs.(*fakeVMs).noRunner = true })
	created := make(chan error)
	go func() {
		_, err := h.Create(t.Context(), testRole, testTask, testGoal)
		created <- err
	}()
	for len(h.List()) == 0 {
		time.Sleep(time.Millisecond)
	}
	must(t, h.Kill(t.Context(), firstChild))
	if err := <-created; err == nil {
		t.Fatal("Create succeeded for a killed child")
	}
	h.requireNothingLeft(t)
}

func TestCrashEndsTheChildAndCleansUp(t *testing.T) {
	h := newHub(t, nil)
	name := h.create(t)
	h.vms.crash("grove-" + name)
	if got := <-h.crashed; got != name {
		t.Fatalf("crashed = %q", got)
	}
	h.requireState(t, name, child.Ended)
	h.requireNothingLeft(t)
}

func TestKillIsNotACrashAndNamesAreNotReused(t *testing.T) {
	h := newHub(t, nil)
	must(t, h.Kill(t.Context(), h.create(t)))
	h.requireNothingLeft(t)
	if name := h.create(t); name != secondChild {
		t.Fatalf("name = %q, want %q", name, secondChild)
	}
	select {
	case name := <-h.crashed:
		t.Fatalf("%s was reported as crashed", name)
	default:
	}
	if err := h.Kill(t.Context(), "../children"); !errors.Is(err, child.ErrUnknownChild) {
		t.Fatalf("err = %v", err)
	}
}

func TestStrangersAreRefused(t *testing.T) {
	h := newHub(t, nil)
	name := h.create(t)
	b, err := briefing.Read(h.vms.folders["grove-"+name])
	must(t, err)
	for what, hello := range map[string]message.HelloBody{
		"wrong token":       {Name: name, Token: "guess"},
		"unknown name":      {Name: secondChild, Token: b.Config.Token},
		"second connection": {Name: name, Token: b.Config.Token},
	} {
		t.Run(what, func(t *testing.T) {
			tcp, err := net.Dial("tcp", h.HubAddress)
			must(t, err)
			conn := message.NewConn(tcp)
			defer conn.Close()
			m, err := message.New(message.Hello, "", hello)
			must(t, err)
			must(t, conn.Send(m))
			if m, err := conn.ReceiveWithin(time.Second); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("not refused: %v, %v", m, err)
			}
		})
	}
	h.requireState(t, name, child.Working)
}

func TestKillAll(t *testing.T) {
	h := newHub(t, nil)
	h.create(t)
	h.create(t)
	must(t, h.KillAll(t.Context()))
	h.requireNothingLeft(t)
}
