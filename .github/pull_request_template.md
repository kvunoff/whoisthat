## Summary

<!-- What changed and why. Link the issue or plan if there is one. -->

Closes #

## Release label

<!-- CI requires one of: bug, enhancement, documentation, dependencies, internal, ignore-for-release.
     The PR labels workflow adds a derived label automatically when none is present. -->

- [ ] Release label present (`bug` / `enhancement` / `documentation` / `dependencies` / `internal` / `ignore-for-release`)

## Documentation

<!-- Required for any user-visible change. See docs/developers/documentation.md.
     If no docs are needed, add the `no-docs` label and explain in Evidence. -->

- [ ] User-visible behavior changed; canonical page updated: `...`
- [ ] New or changed CLI command / config key / IPC command / doctor category
- [ ] `since` / `status` / `changed_in` updated when applicable
- [ ] Breaking change: migration section or deprecation banner
- [ ] Screenshots updated if the TUI changed
- [ ] Old URLs redirected if a page moved or was removed
- [ ] No documentation change needed (explain in Evidence)

## IPC compatibility

<!-- core/core is a public contract for third-party clients. -->

- [ ] No IPC change
- [ ] Additive only: new fields have Rust `default` / Go `omitzero`, old peers parse new payloads
- [ ] Breaking IPC: protocol epoch bumped in the same change

## Evidence

<!-- What was actually run. For security-sensitive changes (capabilities,
     TUN, firewall, IPC auth, packaging) state what was verified in a
     container/VM and what was not. -->

- Ran:
- Not run, and why:

## Checks

- [ ] `./scripts/check-docs.sh`
- [ ] `./scripts/check-docs.test.sh`
- [ ] `./scripts/check-versions.sh`
- [ ] `npm run docs:build` (docs changes)
- [ ] `make lint` and `make test` (code changes), plus relevant extras:
      `make test-e2e`, `make integration`, `make test-race`, `make coverage`,
      `make test-bump`, `make test-core-e2e`, `make test-xray`
