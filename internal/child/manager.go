// Package child creates and kills children, and keeps each child's state. A
// child is a briefing folder on the Mac and a VM that can read it.
package child

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"grove/internal/briefing"
	"grove/internal/lima"
)

const (
	baseVM   = "grove-base"
	vmPrefix = "grove-" // keeps Grove's VMs apart from your other Lima VMs

	// cleanupLimit is separate from the caller's time limit, because cleaning
	// up is needed most when that limit has already run out.
	cleanupLimit = time.Minute
)

// vmSize is small so that several children fit on one Mac.
var vmSize = lima.Size{CPUs: 2, MemoryGiB: 2}

var (
	ErrUnknownRole  = errors.New("unknown role")
	ErrUnknownChild = errors.New("unknown child")
	ErrRefused      = errors.New("connection refused")
	ErrEnded        = errors.New("child ended before it was ready")
)

// VMs is what the manager needs from Lima. Tests use a fake one.
type VMs interface {
	Exists(ctx context.Context, name string) (bool, error)
	Clone(ctx context.Context, base, name string, size lima.Size, mount lima.Mount) error
	Start(ctx context.Context, name string) error
	Delete(ctx context.Context, name string) error
}

// Options is everything a Manager needs to know.
type Options struct {
	VMs         VMs
	ChildrenDir string // absolute, because Lima needs an absolute path
	RulesPath   string
	RolesDir    string
	HubAddress  string        // where a runner finds the hub, as seen from a VM
	CreateLimit time.Duration // how long a child may take to become ready

	// OnCrash is told about a working child whose connection was lost.
	// cleanupErr is not nil if its VM or folder could not be removed.
	OnCrash func(name string, cleanupErr error)
}

// Manager is the only part of Grove that creates or removes children.
type Manager struct {
	Options
	rules string
	roles map[string]string

	mu      sync.Mutex // guards records, and the state in each record
	records map[string]*record
}

// NewManager reads the rules and roles that every briefing is made from.
func NewManager(options Options) (*Manager, error) {
	rules, err := os.ReadFile(options.RulesPath)
	if err != nil {
		return nil, fmt.Errorf("read rules: %w", err)
	}
	roles, err := loadRoles(options.RolesDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(options.ChildrenDir, 0o700); err != nil {
		return nil, err
	}
	return &Manager{
		Options: options,
		rules:   string(rules),
		roles:   roles,
		records: make(map[string]*record),
	}, nil
}

// Create makes a child and returns its name once its runner has said it is
// ready. If any step fails, it removes everything it made.
func (m *Manager) Create(ctx context.Context, role, task, goal string) (string, error) {
	roleText, known := m.roles[role]
	if !known {
		return "", fmt.Errorf("%w: %q", ErrUnknownRole, role)
	}
	ctx, cancel := context.WithTimeout(ctx, m.CreateLimit)
	defer cancel()

	// The record, with its token, exists before the VM does. The runner may
	// connect while Start is still waiting for Lima.
	name, rec, err := m.register(ctx, role, cancel)
	if err != nil {
		return "", err
	}
	defer rec.vm.Unlock() // register locked it

	b := briefing.Briefing{
		Rules: m.rules, Role: roleText, Task: task, Goal: goal,
		Config: briefing.Config{Name: name, HubAddress: m.HubAddress, Token: rec.token},
	}
	if err := m.build(ctx, name, rec, b); err != nil {
		m.end(name, reasonFailed)
		return "", errors.Join(err, m.remove(ctx, name))
	}
	return name, nil
}

// build does the slow part of Create, one step after the other.
func (m *Manager) build(ctx context.Context, name string, rec *record, b briefing.Briefing) error {
	dir := m.briefingDir(name)
	if err := b.Write(dir); err != nil {
		return err
	}
	mount := lima.Mount{Location: dir, MountPoint: briefing.MountPoint}
	if err := m.VMs.Clone(ctx, baseVM, vmName(name), vmSize, mount); err != nil {
		return err
	}
	if err := m.VMs.Start(ctx, vmName(name)); err != nil {
		return err
	}
	select {
	case <-rec.ready:
		return nil
	case <-rec.ended:
		return ErrEnded
	case <-ctx.Done():
		return fmt.Errorf("runner never said ready: %w", ctx.Err())
	}
}

// register claims the first free name for a role and records the child. The
// record's vm lock is already held when it becomes visible to others.
func (m *Manager) register(ctx context.Context, role string, stopCreating context.CancelFunc) (string, *record, error) {
	for number := 1; ; number++ {
		name := fmt.Sprintf("%s-%d", role, number)
		taken, err := m.VMs.Exists(ctx, vmName(name))
		if err != nil {
			return "", nil, err
		}
		if taken {
			continue
		}

		m.mu.Lock()
		if _, used := m.records[name]; used {
			m.mu.Unlock()
			continue
		}
		// Mkdir fails if the folder is there from an earlier run.
		err = os.Mkdir(m.briefingDir(name), 0o700)
		if err != nil {
			m.mu.Unlock()
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			return "", nil, err
		}
		rec := &record{
			token:        rand.Text(),
			state:        Creating,
			ready:        make(chan struct{}),
			ended:        make(chan struct{}),
			stopCreating: stopCreating,
		}
		rec.vm.Lock()
		m.records[name] = rec
		m.mu.Unlock()
		return name, rec, nil
	}
}

// Connected checks a runner's token. A child may connect only once: a runner
// that lost its connection has crashed.
func (m *Manager) Connected(name, token string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, known := m.records[name]
	if !known || subtle.ConstantTimeCompare([]byte(rec.token), []byte(token)) != 1 {
		return fmt.Errorf("%w: wrong name or token", ErrRefused)
	}
	if rec.connected || rec.state != Creating {
		return fmt.Errorf("%w: %s has already connected or ended", ErrRefused, name)
	}
	rec.connected = true
	return nil
}

// Ready moves a child from creating to working. In any other state it does nothing.
func (m *Manager) Ready(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec := m.records[name]; rec != nil && rec.state == Creating {
		rec.state = Working
		close(rec.ready)
	}
}

// Disconnected ends a child whose connection was lost. If the hub ended the
// child itself, losing the connection is expected and nothing happens.
func (m *Manager) Disconnected(name string) {
	before, ended := m.end(name, reasonCrashed)
	if !ended || before == Creating { // Create cleans up after itself
		return
	}
	err := m.removeWhenFree(context.Background(), name)
	if m.OnCrash != nil {
		m.OnCrash(name, err)
	}
}

// Kill ends a child and removes its VM and folder. Killing it again is safe,
// and finishes the job if removing failed the first time.
func (m *Manager) Kill(ctx context.Context, name string) error {
	m.mu.Lock()
	_, known := m.records[name]
	m.mu.Unlock()
	if !known {
		return fmt.Errorf("%w: %q", ErrUnknownChild, name)
	}
	m.end(name, reasonKilled)
	return m.removeWhenFree(ctx, name)
}

// KillAll ends every child, all at the same time.
func (m *Manager) KillAll(ctx context.Context) error {
	var (
		wait sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, c := range m.List() {
		if c.State == Ended {
			continue
		}
		wait.Go(func() {
			if err := m.Kill(ctx, c.Name); err != nil {
				mu.Lock()
				defer mu.Unlock()
				errs = append(errs, err)
			}
		})
	}
	wait.Wait()
	return errors.Join(errs...)
}

// Child is what others may know about a child. It leaves out the token.
type Child struct {
	Name   string
	State  State
	Reason string // why it ended
}

// List returns every child of this run, in order of name.
func (m *Manager) List() []Child {
	m.mu.Lock()
	defer m.mu.Unlock()
	children := make([]Child, 0, len(m.records))
	for name, rec := range m.records {
		children = append(children, Child{Name: name, State: rec.state, Reason: rec.reason})
	}
	slices.SortFunc(children, func(a, b Child) int { return cmp.Compare(a.Name, b.Name) })
	return children
}

// end moves a child to ended. It reports the state before, and whether this
// call was the one that ended it. The first reason wins.
func (m *Manager) end(name, reason string) (before State, ended bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[name]
	before = rec.state
	if before == Ended {
		return before, false
	}
	rec.state, rec.reason = Ended, reason
	close(rec.ended)
	rec.stopCreating()
	return before, true
}

// removeWhenFree waits for Create to finish with the VM, then removes it.
func (m *Manager) removeWhenFree(ctx context.Context, name string) error {
	m.mu.Lock()
	rec := m.records[name]
	m.mu.Unlock()
	rec.vm.Lock()
	defer rec.vm.Unlock()
	return m.remove(ctx, name)
}

// remove deletes the VM, then the folder, even if ctx is already cancelled.
// The caller holds the record's vm lock. Removing twice is harmless.
func (m *Manager) remove(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
	defer cancel()
	if err := m.VMs.Delete(ctx, vmName(name)); err != nil {
		return err
	}
	return os.RemoveAll(m.briefingDir(name))
}

func (m *Manager) briefingDir(name string) string { return filepath.Join(m.ChildrenDir, name) }

func vmName(child string) string { return vmPrefix + child }
