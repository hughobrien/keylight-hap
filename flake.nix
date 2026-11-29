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
      forEachSystem = nixpkgs.lib.genAttrs ci.lib.systems;
      version = "0.1.0";

      mkPackage =
        pkgs:
        pkgs.buildGo127Module {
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
          vendorHash = "sha256-kkQfn30EJ40AwWJdCsFYK9czkSMth2co5V7BUrXGIwQ=";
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

      defaultModule =
        { pkgs, lib, ... }:
        {
          imports = [ ./nix/module.nix ];
          services.keylight-hap.package =
            lib.mkDefault
              self.packages.${pkgs.stdenv.hostPlatform.system}.default;
        };
    in
    ci.lib.repo {
      inherit self;
      lintArgs.markdownExclude = [ "docs/superpowers" ];
      packages =
        p:
        [
          p.go_1_27
          p.gopls
          p.gotools
          p.go-tools
        ]
        # clang on Darwin shadows Xcode clang; only the Linux -race check needs it.
        ++ p.lib.optionals p.stdenv.hostPlatform.isLinux [ p.clang ];
      env.GOTOOLCHAIN = "local";
      checks = p: {
        gofmt = {
          command = "drift=$(gofmt -l . | grep -v '^vendor/' || true); [ -z \"$drift\" ] || { echo \"gofmt drift: $drift\"; exit 1; }";
          quick = true;
          inBuildOf = mkPackage p;
        };
        vet = {
          command = "go vet ./...";
          quick = true;
          inBuildOf = mkPackage p;
        };
        test = {
          command = "go test ./...";
          quick = true;
          inBuildOf = mkPackage p;
        };
        race = {
          command = "CGO_ENABLED=1 CC=clang go test -race ./...";
          # The race detector needs clang, which is only in the devShell on Linux.
          linuxOnly = true;
          inBuildOf = mkPackage p;
        };
      };
      outputs = {
        nixosModules = {
          default = defaultModule;
          keylight-hap = defaultModule;
        };

        packages = forEachSystem (
          system:
          let
            pkg = mkPackage nixpkgs.legacyPackages.${system};
          in
          {
            default = pkg;
            keylight-hap = pkg;
          }
        );

        apps = forEachSystem (
          system:
          let
            pkg = mkPackage nixpkgs.legacyPackages.${system};
          in
          {
            default = {
              type = "app";
              program = nixpkgs.lib.getExe pkg;
              inherit (pkg) meta;
            };
          }
        );
      };
    };
}
