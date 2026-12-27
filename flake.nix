{
  # prq — `nix run github:akira-toriyama/prq` or `nix profile install`.
  #
  # The primary distribution is the Homebrew cask (see .goreleaser.yaml); this
  # flake is the secondary, source-built channel. version stays "dev" on purpose
  # — a source build has no release number, so there is nothing to go stale (the
  # commit is stamped from the flake's own git rev instead).
  #
  # vendorHash pins the vendored go modules; when go.mod/go.sum change, set it
  # back to pkgs.lib.fakeHash, run `nix build`, and paste the hash nix prints
  # ("got: sha256-...").
  description = "One-call PR state synthesis for AI coding agents — why is this PR blocked?";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs = { self, nixpkgs, flake-utils }:
    flake-utils.lib.eachDefaultSystem (system:
      let
        pkgs = import nixpkgs { inherit system; };
        version = "dev";
        rev = self.shortRev or self.dirtyShortRev or "unknown";
        v = "github.com/akira-toriyama/prq/internal/version";
        # nixos-unstable ships go 1.27.4, whose standard library has four
        # vulnerabilities that govulncheck finds in prq and go 1.27.5 fixes, so
        # an older go is rebuilt from the 1.27.5 source. Once flake.lock moves to
        # a nixpkgs with go 1.27.5 or later, this is pkgs.go: delete the override.
        go =
          if pkgs.lib.versionAtLeast pkgs.go.version "1.27.5" then pkgs.go
          else pkgs.go.overrideAttrs (finalAttrs: _: {
            version = "1.27.5";
            src = pkgs.fetchurl {
              url = "https://go.dev/dl/go${finalAttrs.version}.src.tar.gz";
              hash = "sha256-cri6xmlmaxpycG8HA7q/iTbzFhg6/UzcR5rbKlmzR3k=";
            };
          });
      in
      {
        # The Nix sandbox cannot download toolchains, so the builder's own go IS
        # the build toolchain: this path builds with the `go` above, not with
        # go.mod's `toolchain` line. Keep `go` at or past that line, or a stdlib
        # security fix does not reach this path.
        packages.default = (pkgs.buildGoModule.override { inherit go; }) {
          pname = "prq";
          inherit version;
          src = ./.;
          # go.sum sha256: 021a17d86a67ac1077f793b5abe2ece671fa7bf32da0fd63608590b7330b0d4e
          # vendor/modules.txt sha256: 7696b378286e613d6bb7da004f880061ff4358a99aaf15fe098ed5f063091157
          vendorHash = "sha256-Mf+9zvNxRultb+bIXLSTo2dTufICwYlNaFu5J7dImhM=";
          ldflags = [
            "-s" "-w"
            "-X ${v}.Version=${version}"
            "-X ${v}.Commit=${rev}"
          ];
          subPackages = [ "cmd/prq" ];
          meta = with pkgs.lib; {
            description = "One-call PR state synthesis for AI coding agents — why is this PR blocked?";
            homepage = "https://github.com/akira-toriyama/prq";
            license = licenses.mit;
            mainProgram = "prq";
          };
        };

        apps.default = flake-utils.lib.mkApp {
          drv = self.packages.${system}.default;
          name = "prq";
        };

        devShells.default = pkgs.mkShell {
          # go (not a pinned go_1_xx — nixpkgs removes EOL versions): a local go
          # at or past go.mod's `toolchain` line satisfies it with no download
          # (downloaded toolchains do not run on non-FHS NixOS), so this is the
          # `go` above.
          packages = [ go pkgs.golangci-lint pkgs.goreleaser pkgs.git-cliff pkgs.govulncheck ];
        };
      });
}
