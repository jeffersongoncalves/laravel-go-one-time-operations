package onetimeoperations_test

import (
	"context"
	"errors"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/queuetest"

	ops "github.com/jeffersongoncalves/laravel-go-one-time-operations"
)

func newApp(t *testing.T, pkg *ops.Package) *laraveltest.Client {
	t.Helper()
	return laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{pkg},
	}, laraveltest.Env(map[string]string{"DATABASE_URL": "sqlite::memory:"}), laraveltest.RefreshDatabase)
}

func counter(n *[]string, name string) func(context.Context) error {
	return func(context.Context) error { *n = append(*n, name); return nil }
}

func TestProcessRunsPendingOnceInNameOrder(t *testing.T) {
	var ran []string
	fail := true
	pkg := ops.New(
		ops.Operation{Name: "2026_02_b", Sync: true, Run: counter(&ran, "b")},
		ops.Operation{Name: "2026_01_a", Sync: true, Run: counter(&ran, "a")},
		ops.Operation{Name: "2026_03_c", Sync: true, Run: func(context.Context) error {
			if fail {
				return errors.New("boom")
			}
			ran = append(ran, "c")
			return nil
		}},
	)
	client := newApp(t, pkg)
	ctx := client.Context()

	done, err := pkg.Process(ctx, ops.Options{})
	if err == nil || len(done) != 2 || len(ran) != 2 || ran[0] != "a" || ran[1] != "b" {
		t.Fatalf("first run: done=%v ran=%v err=%v", done, ran, err)
	}
	// c failed inline, so it is still pending; a and b don't run again.
	fail = false
	done, err = pkg.Process(ctx, ops.Options{})
	if err != nil || len(done) != 1 || done[0] != "2026_03_c" || len(ran) != 3 {
		t.Fatalf("second run: done=%v ran=%v err=%v", done, ran, err)
	}
	if done, _ := pkg.Process(ctx, ops.Options{}); len(done) != 0 {
		t.Fatalf("third run: %v", done)
	}
	// A named operation runs again.
	if done, err := pkg.Process(ctx, ops.Options{Name: "2026_01_a"}); err != nil || len(done) != 1 || len(ran) != 4 {
		t.Fatalf("named: %v %v", done, err)
	}
	if _, err := pkg.Process(ctx, ops.Options{Name: "nope"}); !errors.Is(err, ops.ErrUnknown) {
		t.Fatalf("unknown = %v", err)
	}
	if n, _ := model.Query[ops.Record]().WhereEq("dispatched", ops.Sync).Count(ctx); n != 4 {
		t.Fatalf("records = %d", n)
	}
}

func TestAsyncTagsTestModeAndStates(t *testing.T) {
	var ran []string
	pkg := ops.New(
		ops.Operation{Name: "a", Tag: "deploy", Queue: "slow", Run: counter(&ran, "a")},
		ops.Operation{Name: "b", Tag: "other", Sync: true, Run: counter(&ran, "b")},
	)
	client := newApp(t, pkg)
	ctx := client.Context()
	jobs := queuetest.New(client)

	if done, _ := pkg.Process(ctx, ops.Options{Test: true, Sync: true}); len(done) != 2 || len(ran) != 2 {
		t.Fatalf("test mode: %v %v", done, ran)
	}
	states, _ := pkg.States(ctx)
	if states[0].Status != ops.Pending || states[1].Status != ops.Pending {
		t.Fatalf("test mode recorded: %+v", states)
	}

	done, err := pkg.Process(ctx, ops.Options{Tags: []string{"deploy"}})
	if err != nil || len(done) != 1 || len(ran) != 2 {
		t.Fatalf("tagged async: %v %v %v", done, ran, err)
	}
	jobs.AssertPushed(func(j queuetest.Job[ops.Job]) bool { return j.Job.Name == "a" && j.Queue == "slow" })

	client.Attempt(ops.Job{Name: "a"}).AssertSucceeded()
	if len(ran) != 3 {
		t.Fatalf("job did not run: %v", ran)
	}

	states, _ = pkg.States(ctx)
	if states[0].Status != ops.Processed || states[0].Record.Dispatched != ops.Async || states[1].Status != ops.Pending {
		t.Fatalf("states = %+v", states)
	}
	// An operation that ran and is no longer listed is disposed.
	_ = model.Create(ctx, &ops.Record{Name: "gone", Dispatched: ops.Sync})
	states, _ = pkg.States(ctx)
	if len(states) != 3 || states[2].Name != "gone" || states[2].Status != ops.Disposed {
		t.Fatalf("disposed = %+v", states)
	}
}

func TestCommands(t *testing.T) {
	var ran []string
	pkg := ops.New(ops.Operation{Name: "a", Run: counter(&ran, "a")})
	client := newApp(t, pkg)

	client.Command("operations:show pending").AssertSuccessful().AssertOutputContains("pending")
	client.Command("operations:process --sync").AssertSuccessful()
	if len(ran) != 1 {
		t.Fatalf("ran = %v", ran)
	}
	client.Command("operations:show processed").AssertSuccessful().AssertOutputContains("sync")
	client.Command("operations:process --sync --async").AssertFailed()
}
