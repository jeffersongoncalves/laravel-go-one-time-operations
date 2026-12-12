// Package onetimeoperations runs code once per environment, after a deploy: data fixes,
// backfills, seeding new settings. Each operation runs once, in name order, inline or on the
// queue, and an operations table records what already ran.
//
// A take on timokoerber/laravel-one-time-operations. Go has no operation files to discover, so
// the app lists its operations in code.
package onetimeoperations

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/queue"
	"go.laravel.com/schema"
)

// Operation is code that runs once. Name is unique and sets the order: prefix it with a date
// (2026_12_12_120000_backfill_slugs) like a migration.
type Operation struct {
	Name string
	// Sync runs it inline by operations:process; otherwise it is dispatched as a job, as in PHP.
	Sync  bool
	Queue string // queue of the job, default Config.Queue
	Tag   string // operations:process --tag=x runs only the operations tagged x
	Run   func(ctx context.Context) error
}

// Dispatched values stored in operations.dispatched.
const (
	Async = "async"
	Sync  = "sync"
)

// Record is a row of the operations table: an operation that ran (or was queued).
type Record struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	Dispatched  string     `json:"dispatched"`
	ProcessedAt *time.Time `json:"processed_at"`
}

func (Record) TableName() string { return "operations" }

// Migrations creates the operations table.
var Migrations = []db.Migration{{Name: "2026_12_12_500000_create_operations_table", Run: func(ctx context.Context) error {
	return schema.Create(ctx, "operations", func(t *schema.Blueprint) {
		t.ID()
		t.String("name")
		t.String("dispatched").Length(10)
		t.Timestamp("processed_at").Nullable()
		t.Index("name")
	})
}}}

// Config sets where async operations are queued.
type Config struct {
	Connection string // ONE_TIME_OPERATIONS_QUEUE_CONNECTION, default the app's
	Queue      string // ONE_TIME_OPERATIONS_QUEUE, default the connection's
}

// Package holds the app's operations and installs the table, the commands and the job.
type Package struct {
	operations []Operation
	configure  []func(cfg *Config)
	config     Config
}

// New returns the package with the app's operations.
func New(operations ...Operation) *Package { return &Package{operations: operations} }

// Configure adds code overrides, run after the environment is read.
func (p *Package) Configure(configure ...func(cfg *Config)) *Package {
	p.configure = append(p.configure, configure...)
	return p
}

func (p *Package) Register(app *laravel.Registrar) error {
	seen := map[string]bool{}
	for _, op := range p.operations {
		if op.Name == "" || op.Run == nil {
			return fmt.Errorf("onetimeoperations: operation %q needs a name and a Run func", op.Name)
		}
		if seen[op.Name] {
			return fmt.Errorf("onetimeoperations: operation %q is listed twice", op.Name)
		}
		seen[op.Name] = true
	}
	env := app.Env()
	cfg := Config{
		Connection: env.String("ONE_TIME_OPERATIONS_QUEUE_CONNECTION", ""),
		Queue:      env.String("ONE_TIME_OPERATIONS_QUEUE", ""),
	}
	for _, c := range p.configure {
		c(&cfg)
	}
	p.config = cfg
	app.Migrations(Migrations...)
	app.Commands(&ProcessCommand{}, &ShowCommand{})
	app.Jobs(Job{})
	app.Services(p)
	return nil
}

// From returns the registered package.
func From(ctx context.Context) *Package { return laravel.ServicesOf[*Package](ctx) }

// Operation returns the operation named name.
func (p *Package) Operation(name string) (Operation, bool) {
	i := slices.IndexFunc(p.operations, func(o Operation) bool { return o.Name == name })
	if i < 0 {
		return Operation{}, false
	}
	return p.operations[i], true
}

// Status of an operation.
const (
	Pending   = "pending"   // listed, never ran
	Processed = "processed" // listed and ran
	Disposed  = "disposed"  // ran, no longer listed
)

// State is an operation with its status and, once it ran, its last record.
type State struct {
	Name   string
	Status string
	Record *Record
}

// States lists every operation, listed or disposed, by name.
func (p *Package) States(ctx context.Context) ([]State, error) {
	records, err := model.Query[Record]().OrderBy("id").Get(ctx)
	if err != nil {
		return nil, err
	}
	last := map[string]Record{}
	for _, r := range records {
		last[r.Name] = r
	}
	var states []State
	for _, op := range p.operations {
		s := State{Name: op.Name, Status: Pending}
		if r, ok := last[op.Name]; ok {
			s.Status, s.Record = Processed, &r
		}
		states = append(states, s)
	}
	for name, r := range last {
		if _, ok := p.Operation(name); !ok {
			states = append(states, State{Name: name, Status: Disposed, Record: &r})
		}
	}
	slices.SortFunc(states, func(a, b State) int { return cmp.Compare(a.Name, b.Name) })
	return states, nil
}

// Options narrow and steer Process.
type Options struct {
	Name  string   // run only this operation, even if it already ran
	Tags  []string // run only pending operations with one of these tags
	Sync  bool     // run every operation inline
	Async bool     // queue every operation
	Test  bool     // run without recording: the operations stay pending
}

// ErrUnknown is returned by Process for an Options.Name that isn't listed.
var ErrUnknown = errors.New("onetimeoperations: unknown operation")

// Process runs the pending operations in name order (or Options.Name) and returns the names it
// ran or queued. An inline operation is recorded after it succeeds, so a failed one stays
// pending; a queued one is recorded when it is dispatched, as in PHP. It stops at the first error.
func (p *Package) Process(ctx context.Context, opts Options) ([]string, error) {
	var run []Operation
	if opts.Name != "" {
		op, ok := p.Operation(opts.Name)
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrUnknown, opts.Name)
		}
		run = []Operation{op}
	} else {
		states, err := p.States(ctx)
		if err != nil {
			return nil, err
		}
		for _, s := range states {
			op, ok := p.Operation(s.Name)
			if ok && s.Status == Pending && (len(opts.Tags) == 0 || slices.Contains(opts.Tags, op.Tag)) {
				run = append(run, op)
			}
		}
	}
	var done []string
	for _, op := range run {
		sync := (op.Sync || opts.Sync) && !opts.Async
		if sync {
			if err := op.Run(ctx); err != nil {
				return done, fmt.Errorf("onetimeoperations: %s: %w", op.Name, err)
			}
		}
		if !opts.Test {
			dispatched := Async
			if sync {
				dispatched = Sync
			}
			now := time.Now().UTC()
			if err := model.Create(ctx, &Record{Name: op.Name, Dispatched: dispatched, ProcessedAt: &now}); err != nil {
				return done, err
			}
		}
		if !sync {
			pending := queue.OnConnection(p.config.Connection).OnQueue(cmp.Or(op.Queue, p.config.Queue))
			if _, err := pending.Dispatch(ctx, Job{Name: op.Name}); err != nil {
				return done, fmt.Errorf("onetimeoperations: %s: %w", op.Name, err)
			}
		}
		done = append(done, op.Name)
	}
	return done, nil
}

// Job runs a queued operation.
type Job struct {
	Name string `json:"name"`
}

func (Job) JobName() string { return "one-time-operations.process" }

func (j Job) Handle(ctx context.Context) error {
	op, ok := From(ctx).Operation(j.Name)
	if !ok {
		return queue.Fail(fmt.Errorf("%w: %s", ErrUnknown, j.Name))
	}
	return op.Run(ctx)
}

// ProcessCommand is operations:process [name] [--sync] [--async] [--test] [--tag=x].
type ProcessCommand struct {
	sync, async, test bool
	tags              string
}

func (*ProcessCommand) Name() string        { return "operations:process" }
func (*ProcessCommand) Description() string { return "Run the pending one-time operations" }

func (c *ProcessCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&c.sync, "sync", false, "Run every operation inline")
	flags.BoolVar(&c.async, "async", false, "Queue every operation")
	flags.BoolVar(&c.test, "test", false, "Run without recording the operations")
	flags.StringVar(&c.tags, "tag", "", "Run only the operations with these comma-separated `tags`")
}

func (*ProcessCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "name", Description: "Run only this operation, even if it already ran"}}
}

func (c *ProcessCommand) Run(ctx context.Context, out *console.Console) error {
	if c.sync && c.async {
		return errors.New("--sync and --async can't be combined")
	}
	opts := Options{Sync: c.sync, Async: c.async, Test: c.test}
	if len(out.Args) > 0 {
		opts.Name = out.Args[0]
	}
	if c.tags != "" {
		opts.Tags = strings.Split(c.tags, ",")
	}
	done, err := From(ctx).Process(ctx, opts)
	for _, name := range done {
		out.Stepf("Processed %s", name)
	}
	if err != nil {
		return err
	}
	if len(done) == 0 {
		out.Info("No operations to process.")
	}
	return nil
}

// ShowCommand is operations:show [pending|processed|disposed...].
type ShowCommand struct{}

func (*ShowCommand) Name() string        { return "operations:show" }
func (*ShowCommand) Description() string { return "List the one-time operations and their status" }

func (*ShowCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "status", Description: "Show only pending, processed or disposed operations", Many: true}}
}

func (*ShowCommand) Run(ctx context.Context, out *console.Console) error {
	states, err := From(ctx).States(ctx)
	if err != nil {
		return err
	}
	var rows [][]string
	for _, s := range states {
		if len(out.Args) > 0 && !slices.Contains(out.Args, s.Status) {
			continue
		}
		dispatched, at := "", ""
		if s.Record != nil {
			dispatched = s.Record.Dispatched
			if s.Record.ProcessedAt != nil {
				at = s.Record.ProcessedAt.Format(time.DateTime)
			}
		}
		rows = append(rows, []string{s.Name, s.Status, dispatched, at})
	}
	if len(rows) == 0 {
		out.Info("No operations found.")
		return nil
	}
	out.Table([]string{"Name", "Status", "Dispatched", "Processed at"}, rows)
	return nil
}
