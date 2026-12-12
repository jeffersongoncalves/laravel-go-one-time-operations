# Laravel Go One-Time Operations

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-one-time-operations?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-one-time-operations/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-one-time-operations/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-one-time-operations/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-one-time-operations?style=flat-square)](LICENSE.md)

Run code once per environment, after a deploy, in a [Laravel for Go](https://go.laravel.com) app: data fixes, backfills, seeding new settings. Each operation runs once, in name order, inline or on the queue, and an `operations` table records what already ran.

Go take on [timokoerber/laravel-one-time-operations](https://github.com/TimoKoerber/laravel-one-time-operations). Go has no operation files to discover, so the app lists its operations in code.

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-one-time-operations
```

```go
import ops "github.com/jeffersongoncalves/laravel-go-one-time-operations"

laravel.Options{
	Packages: []laravel.Package{ops.New(
		ops.Operation{Name: "2026_12_12_120000_backfill_slugs", Sync: true, Run: backfillSlugs},
		ops.Operation{Name: "2026_12_13_090000_rebuild_search", Queue: "slow", Tag: "search", Run: rebuildSearch},
	)},
}
```

The package registers the `operations` migration, the `operations:process` and `operations:show` commands, and the job that runs queued operations. Run `laravel migrate`.

`Name` is unique and sets the order: prefix it with a date like a migration. As in PHP, an operation is queued unless `Sync` is set.

| Env | Default | |
|---|---|---|
| `ONE_TIME_OPERATIONS_QUEUE_CONNECTION` | the app's | connection of queued operations |
| `ONE_TIME_OPERATIONS_QUEUE` | the connection's | queue of queued operations (`Operation.Queue` wins) |

## Usage

Add `laravel operations:process` to your deploy, after `laravel migrate`.

```bash
laravel operations:process                  # every pending operation, in name order
laravel operations:process --sync           # run them all inline (or --async to queue them all)
laravel operations:process --tag=search     # only pending operations with these comma-separated tags
laravel operations:process --test           # run without recording: they stay pending
laravel operations:process 2026_12_12_120000_backfill_slugs  # this one, even if it already ran

laravel operations:show                     # name, status, dispatched, processed at
laravel operations:show pending disposed    # pending, processed, disposed (ran, no longer listed)
```

From code:

```go
pkg := ops.From(ctx)
names, err := pkg.Process(ctx, ops.Options{Tags: []string{"search"}})
states, err := pkg.States(ctx) // ops.Pending, ops.Processed, ops.Disposed
```

An inline operation is recorded after it succeeds, so a failed one stays pending and runs on the next deploy; `Process` stops at the first error. A queued operation is recorded when it is dispatched, as in PHP: the queue retries it.

## Differences from the PHP package

- Operations are listed in code instead of discovered in an `operations/` directory, so there is no `operations:make`.
- A failed inline operation isn't recorded (PHP records it before running).
- Errors come back as `error`.

## Testing

```bash
go test ./...
```

## License

MIT. See [LICENSE.md](LICENSE.md).
