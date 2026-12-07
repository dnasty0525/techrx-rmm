# Contributing

Thanks for helping out. Bug reports, testing on real Windows/macOS machines, and new integration connectors are the most valuable contributions right now.

## Development

Requires Go 1.24+ and nothing else. The project deliberately uses only the Go standard library.

```bash
make test        # go vet + unit tests
make all         # bin/rmm-server + dist/rmm-agent-* for every platform
./bin/rmm-server -listen 127.0.0.1:8443 -data ./data -agents ./dist -insecure-dev
```

The web console is plain HTML/CSS/JS in `internal/server/web/`, embedded into the server binary. Rebuild the server after editing it.

## Guidelines

- Keep it dependency-free unless there's a very strong reason. Open an issue to discuss first.
- Run `gofmt` and `make test` before sending a PR.
- Escape every server-provided value in the console with `esc()`. Device data (hostnames, software names) is untrusted input.
- New remote actions must be role-checked and written to the audit log.
- Vendor connectors go in `internal/integrations/`: implement `Provider` and call `Register()` in `init()`. Please say in the PR whether you tested it against a real tenant.

## Releases

Maintainers tag `vX.Y.Z`. GitHub Actions then builds every binary, writes `SHA256SUMS`, and publishes the release.
