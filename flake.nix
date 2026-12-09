{
  description = "Hydris development environment";

  inputs = {
    nixpkgs.url = "github:nixos/nixpkgs?ref=nixos-unstable";

    bun2nix = {
      url = "github:nix-community/bun2nix/2.1.2";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };

  outputs = {
    self,
    nixpkgs,
    bun2nix,
    ...
  }: let
    inherit (nixpkgs) lib;

    # temp fix while nixpkgs does not ship the go in go.mod
    goVersion = lib.removePrefix "go " (lib.findFirst (l: lib.hasPrefix "go " l)
      (throw "no go directive in go.mod")
      (lib.splitString "\n" (builtins.readFile ./go.mod)));

    goFor = pkgs:
      pkgs.go_1_27.overrideAttrs (_: {
        version = goVersion;
        src = pkgs.fetchurl {
          url = "https://go.dev/dl/go${goVersion}.src.tar.gz";
          hash = "sha256-c8+4VxrsDAEXdofbhxY9Rqog6XeWcncokaoXZU2aYJk=";
        };
      });

    systems = ["x86_64-linux" "aarch64-linux" "aarch64-darwin"];
    forAllSystems = f: lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});

    version = self.shortRev or self.dirtyShortRev or "dev";

    hydrisFor = pkgs:
      import ./nix {
        inherit version;
        pkgs = pkgs // {buildGoModule = pkgs.buildGoModule.override {go = goFor pkgs;};};
        bun2nix = bun2nix.packages.${pkgs.stdenv.hostPlatform.system}.default;
      };
  in {
    packages = forAllSystems (pkgs: let
      h = hydrisFor pkgs;
    in {
      default = h.hydris;
      inherit (h) hydris hydris-frontend;
    });

    apps = forAllSystems (pkgs:
      lib.mapAttrs (_: drv: {
        type = "app";
        program = lib.getExe drv;
        meta.description = drv.meta.description;
      }) (lib.removeAttrs self.packages.${pkgs.stdenv.hostPlatform.system} ["hydris-frontend"]));

    overlays.default = final: _prev: lib.removeAttrs (hydrisFor final) ["src" "version" "bun2nix"];

    checks = forAllSystems (pkgs: self.packages.${pkgs.stdenv.hostPlatform.system});

    devShells = forAllSystems (pkgs: let
      h = hydrisFor pkgs;

      goTools = with pkgs; [(goFor pkgs) gopls gotools go-tools golangci-lint govulncheck delve];

      protoTools = with pkgs; [buf protobuf protoc-gen-go protoc-gen-go-grpc protoc-gen-connect-go];

      frontendTools = with pkgs; [bun nodejs_22 bun2nix.packages.${pkgs.stdenv.hostPlatform.system}.default];

      pythonTools = with pkgs; [python3 poetry];

      packagingTools = with pkgs; [zip unzip binutils gcc jq];

      editorTools = with pkgs; [nixd alejandra taplo dprint];
    in {
      default = pkgs.mkShell {
        packages = goTools ++ protoTools ++ frontendTools ++ pythonTools ++ packagingTools ++ editorTools ++ [h.hydris];

        GOTOOLCHAIN = "auto";
      };
    });

    formatter = forAllSystems (pkgs: pkgs.alejandra);
  };
}
