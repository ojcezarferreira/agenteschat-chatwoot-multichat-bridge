# Testing

## Develop test first

Every feature and bug fix starts with a failing test. Follow the cycle in the
[agent rules](../AGENTS.md#test-first-development): write one focused test, see
it fail for the expected reason, write the smallest code that passes, refactor.

## Run tests

```sh
go test ./internal/bridge/ -run TestReplyHandoff   # one behavior while developing
go test -race ./...                                # everything
./scripts/check                                    # the gate: run before every commit
```

`scripts/check` fails on unformatted files, `go vet` findings, any failing or
racy test, a run where no package passed, or coverage below **100.0%** of
`./internal/...`. CI runs it on every push and pull request, then builds the image.

## Coverage scope

| Included | Excluded and why |
| --- | --- |
| Every statement in `internal/...` | `main.go`: signal wiring only, its logic lives in `app.Run`. |

Do not add exclusions. When a branch is hard to reach, change the design.

## Test style

- **Real servers, no mocks.** Fake Chatwoot and agentes.chat with `httptest.Server`.
  `internal/bridge/helpers_test.go` has `setup`, which records every call to both
  fakes, serves a configurable message feed, and lets a test force status codes.
- **Real database.** Use `store.Open` on a file in `t.TempDir()`. Force database
  errors by closing the store, dropping a table, or adding a trigger that raises.
  `breakQueues` makes publishing fail; it names a driver table, so a driver
  upgrade may need it updated.
- **Handlers as functions.** Call `handleInbound`, `handleReply`, `handleTimer`,
  and `poll` directly for logic and error paths. Queue backoff is real time, so
  only end-to-end tests go through `Run` (`env.start`).
- **Wait, do not sleep.** Use `waitFor` for asynchronous effects. Sleep only to
  prove that something did *not* happen.
- **Acceptance.** `internal/bridge/acceptance_test.go` holds the end-to-end
  scenarios: conversation, burst, handoff, catch-up after downtime, and route isolation.
  Add one when a change affects a whole flow.
- **References.** Signature tests use the Standard Webhooks reference vector.
  Keep it.
