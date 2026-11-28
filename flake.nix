{
  description = "keylight-hap — exposes Elgato Key Lights to HomeKit via mDNS discovery";

  inputs = {
    ci.url = "git+https://forgejo.wg/hughobrien/ci.git?ref=main";
    nixpkgs.follows = "ci/nixpkgs";
  };

  outputs =
    {
      self,
      ci,
      nixpkgs,
    }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      forEachSystem = f: nixpkgs.lib.genAttrs systems f;

      perSystem = forEachSystem (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          ciLib = ci.lib.forSystem system;
          version = "0.1.0";

          keylight-hap-pkg = pkgs.buildGo127Module {
            pname = "keylight-hap";
            inherit version;
            src = pkgs.lib.fileset.toSource {
              root = ./.;
              fileset = pkgs.lib.fileset.unions [
                ./go.mod
                ./go.sum
                ./cmd
                ./internal
              ];
            };
            # NAR hash of this module set. To refresh after changing deps: set to
            # pkgs.lib.fakeHash, run `nix build .#keylight-hap`, paste the
            # reported `got:` hash here.
            vendorHash = "sha256-FPycfIi6BSAldjaYttjmQexXnuwn+13FRe8PXNGscTo=";
            subPackages = [ "cmd/keylight-hap" ];
            ldflags = [
              "-s"
              "-w"
            ];
            doCheck = true;
            meta = with pkgs.lib; {
              description = "Exposes Elgato Key Lights to HomeKit";
              homepage = "https://forgejo.wg/hughobrien/keylight-hap";
              license = licenses.gpl3Plus;
              platforms = platforms.unix;
              mainProgram = "keylight-hap";
            };
          };

          lintCheck = ciLib.lint {
            inherit self;
            markdownExclude = [ "docs/superpowers" ];
          };

          goGateCheck = keylight-hap-pkg.overrideAttrs (old: {
            pname = "keylight-hap-ci-gate";
            nativeBuildInputs =
              (old.nativeBuildInputs or [ ])
              ++ pkgs.lib.optionals pkgs.stdenv.hostPlatform.isLinux [ pkgs.clang ];
            doCheck = true;
            checkPhase = ''
              runHook preCheck
              export HOME="$TMPDIR"
              go vet ./...
              drift=$(gofmt -l . | grep -v '^vendor/' || true)
              [ -z "$drift" ] || { echo "gofmt drift: $drift"; exit 1; }
              go test ./...
              ${pkgs.lib.optionalString pkgs.stdenv.hostPlatform.isLinux ''
                CGO_ENABLED=1 CC=clang go test -race ./...
              ''}
              runHook postCheck
            '';
          });
        in
        {
          packages = {
            default = keylight-hap-pkg;
            keylight-hap = keylight-hap-pkg;
          };

          apps.default = {
            type = "app";
            program = pkgs.lib.getExe keylight-hap-pkg;
            inherit (keylight-hap-pkg) meta;
          };

          devShells.default = pkgs.mkShell {
            packages =
              (
                with pkgs;
                [
                  go_1_27
                  gopls
                  gotools
                  go-tools
                ]
                ++ lib.optionals stdenv.hostPlatform.isLinux [ clang ]
              )
              ++ ciLib.devShellPackages;
            env = ciLib.devShellEnv // {
              GOTOOLCHAIN = "local";
            };
          };

          checks.gate = pkgs.symlinkJoin {
            name = "gate";
            paths = [
              lintCheck
              goGateCheck
            ];
          };

          formatter = pkgs.nixfmt;
        }
      );

      defaultModule =
        { pkgs, lib, ... }:
        {
          imports = [ ./nix/module.nix ];
          services.keylight-hap.package =
            lib.mkDefault
              self.packages.${pkgs.stdenv.hostPlatform.system}.default;
        };
    in
    {
      nixosModules = {
        default = defaultModule;
        keylight-hap = defaultModule;
      };

      packages = forEachSystem (system: perSystem.${system}.packages);
      apps = forEachSystem (system: perSystem.${system}.apps);
      checks = forEachSystem (system: perSystem.${system}.checks);
      devShells = forEachSystem (system: perSystem.${system}.devShells);
      formatter = forEachSystem (system: perSystem.${system}.formatter);
    };
}
