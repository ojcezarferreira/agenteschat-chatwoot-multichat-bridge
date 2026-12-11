# Agent rules

This repository is a single Go service that bridges Chatwoot and agentes.chat.
Read this file first, then load only the guides your task needs.

## Load only the relevant guide

Use the [documentation index](docs/README.md) to find the guide for your task.
Read the affected guide before you change its behavior. Resolve any conflict
between a guide and the source by reading the source, then fix the guide.

## Test-first development

Develop every feature and bug fix test first. This is not optional.

1. Write one focused test for the next behavior. A bug fix starts with a test
   that reproduces the bug.
2. Run that test alone and confirm it fails for the expected reason, not
   because of a compile error.
3. Write the smallest implementation that makes it pass.
4. Refactor while the tests stay green, then repeat.

Commit each test with the implementation it drives. Follow
[testing](docs/testing.md) for the test style and the coverage gate.

## The gate

`scripts/check` must pass before every commit. It runs gofmt, `go vet`, the
race detector, and requires **100.0% statement coverage** of `./internal/...`.
CI runs the same script. Never lower the bar, skip a test, or add an
exclusion; make the code testable instead. Do not write branches that cannot
fail; inject what you cannot control (clock, HTTP servers, database state).

## Architecture rules

Follow [the architecture](docs/architecture.md).

- Use the Go standard library. The only dependency is `github.com/liustack/sqlite`,
  and only `internal/store` may import it. Adding a dependency needs the
  maintainer's explicit approval.
- Every message step runs from a durable queue. A handler may make at most one
  non-idempotent remote call; chain further steps as new jobs in the same
  transaction that records the first.
- Never log tokens or secrets. Log message content only at debug level.
- Keep code, comments, logs, and documentation in English.

## Documentation maintenance

- Update the affected guide in the same change as the behavior it describes.
- Keep each contract in one authoritative section and link to it elsewhere.
- When adding, moving, or removing a guide, update the [index](docs/README.md).
- Keep plans, reviews, and session notes out of the repository
  (`docs/superpowers/`, `.superpowers/`, and `.ai/` are ignored).

### Writing style

Use plain technical English, active voice, and complete sentences. Keep one
obligation per sentence and one term per concept. Put conditions beside their
actions. Remove repetition before compressing sentences. Keep examples that
prevent errors; omit session history and speculation.
