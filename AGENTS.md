# Terraform Provider Development Guide

Hand-written Terraform Plugin Framework provider (`internal/provider/`). See `CONTRIBUTING.md` for local dev overrides and release steps.

## Commands

```sh
make build                                  # compile bin/terraform-provider-lightfield
make docs                                   # format examples/ and regenerate docs/ (never edit docs/ by hand)
go test ./...                               # acceptance tests against in-process fake API servers (needs terraform >= 1.14 in PATH)
go vet ./...
test -z "$(gofmt -l .)"
terraform fmt -check -recursive examples/
```

## Resource Design Checklist

- **Keep persisted and derived state separate:** Store only persisted API values in writable attributes. Expose derived/effective values (such as legacy feature-flag fallbacks) as read-only `Computed` attributes so `import` writes real overrides on apply instead of silently no-oping.
- **Avoid parallel loose `types.Bool` / `types.String` variables across lifecycle methods:** When a resource supports optional/partial fields, wrap each field's `(config, plan, prior)` state in a small value object with explicit methods (`isOmitted`, `isPlanChanging`, `isApplyChanging`, `checkUnchangedDrift`) instead of juggling ad hoc boolean combinations.
- **Keep `Create` and `Update` separate when partial writes exist:** `Create` sends all configured fields; `Update` sends only fields actually changing in the plan.
- **Validate cross-field dependencies in `ModifyPlan`, not `ValidateConfig`:** `ValidateConfig` sees raw config literals and rejects valid `ignore_changes` plans where `req.Plan` retains the prior state.
- **Handle saved-plan drift on `Optional + Computed` fields:**
  - In `ModifyPlan`, when a write is scheduled, mark omitted `Optional + Computed` fields (and any derived `Computed` fields) unknown so an external change between plan and apply does not fail Terraform after the API write succeeds.
  - In `Update`, read live state before writing and fail with a drift diagnostic if any unchanged field pinned to a known value in the plan (for example via `ignore_changes`) drifted externally.
- **Guard destructive replacement on singleton resources:** Because Terraform `Delete` resets a singleton before recreating it and cannot distinguish normal destroy from replacement, reject creating or replacing a singleton with an incomplete partial config that would fail after reset.

## Required Test Matrix (Singleton / Partial-Config Resources)

Beyond happy-path CRUD, import, and query tests, include fake-server acceptance tests for:

1. **Saved-plan drift on omitted fields:** Plan a partial update, mutate an omitted field externally before apply, and assert apply succeeds and records the live value.
2. **Saved-plan drift on `ignore_changes` fields:** Plan an update with `ignore_changes` on another field, mutate the ignored field externally before apply, and assert apply fails before writing instead of overwriting the live value.
3. **`ignore_changes` with conflicting literal:** Assert a plan succeeds when an ignored config literal would violate a cross-field rule that the retained planned value satisfies.
4. **Import under derived/legacy state:** Import a resource whose derived state differs from persisted state and assert the next apply persists the configured overrides.
5. **Unsafe create/replace:** Assert `ModifyPlan` rejects a partial config that cannot survive reset-then-create.
6. **Destroy under legacy/external state:** Assert `Delete` resets cleanly via the API's reset endpoint even when external or legacy state is active.
