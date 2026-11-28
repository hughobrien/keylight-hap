# keylight-hap

Go daemon and NixOS module that discovers Elgato Key Lights on the LAN via mDNS (`_elg._tcp`) and exposes them to Apple HomeKit via `brutella/hap` (including Adaptive Lighting).

## Commands

Use `cycle` by default for all development rather than editing `main` directly (see [cycle usage](https://forgejo.wg/hughobrien/cycle/src/branch/main/EXAMPLES.md)); all builds, checks, and dev tooling run through Nix and `cycle`:

```sh
nix build .#keylight-hap     # build binary package
nix run .#default            # run keylight-hap
nix develop                  # shell with go_1_27, gopls, gotools, go-tools, and ci lint tools
nix flake check --all-systems --no-build

cycle test-fast              # gofmt, go vet, go test, nixfmt, statix, deadnix, actionlint, rumdl
cycle test-all               # full suite (adds go test -race ./...)
```

To refresh `vendorHash` in `flake.nix` after updating `go.mod` / `go.sum`: set `vendorHash = pkgs.lib.fakeHash;`, run `nix build .#keylight-hap`, and paste the reported `got: sha256-...` hash.

## Architecture

- `cmd/keylight-hap/`: CLI entrypoint, flag/env parsing, mDNS discovery loop, and HAP server lifecycle.
- `internal/elgato/`: HTTP client (`:9123/elgato/*`) and in-memory fake Key Light for tests.
- `internal/discover/`: mDNS browse helper for `_elg._tcp.local.`.
- `internal/bridge/`: HomeKit accessory wiring, PIN + FsStore persistence, Adaptive Lighting schedule persistence, and polling sync loop.
- `internal/unifi/`: opt-in UniFi controller client (`--unifi-kick`) for kicking stuck associated lights.
- `nix/module.nix`: `services.keylight-hap` NixOS module (`AF_NETLINK` is required in `RestrictAddressFamilies` so Go's `net.Interfaces()` works for mDNS advertising).
- `docs/superpowers/`: historical design specs and implementation plans (excluded from `rumdl` checks).

## Workflow & Skills

This repository uses the Forge `standard` archetype (`inputs.ci`, `checks.x86_64-linux.gate`, `.forgejo/workflows/ci.yml`, `.cycle.toml`). Follow the `forge`, `forge-repo`, and `bigthink-deploy` skills when operating here (for `bigthink` deploys, update only the `keylight-hap` flake input in `nixos-bigthink`).
