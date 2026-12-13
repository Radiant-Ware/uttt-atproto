{
  description = "uttt-atproto dev shell: Go service, Postgres, TypeScript client, Rust actors";

  # Pinned so the toolchain does not drift: nixos-25.11 for everything that is stable enough
  # there, and rust-overlay for Rust. nixpkgs still carries rustc 1.99 here, while CI and the
  # actor SDK want 1.100.1 (the SDK needs `atomic_try_update`, which is newer than 25.11's
  # 1.91, and clippy 1.100 changed lints CI enforces). rust-overlay ships the exact upstream
  # release, so this line and the pin in .github/workflows/ci.yml must name the same version:
  # bump them together, and run `cargo clippy --all-targets -- -D warnings` in the same commit.
  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/b6018f87da91d19d0ab4cf979885689b469cdd41";
    rust-overlay = {
      url = "github:oxalica/rust-overlay";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };

  outputs =
    { self, nixpkgs, rust-overlay }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" ];
      forAll = f: nixpkgs.lib.genAttrs systems (system: f system);
      rustVersion = "1.100.1";
    in
    {
      devShells = forAll (system:
        let
          pkgs = import nixpkgs {
            inherit system;
            overlays = [ rust-overlay.overlays.default ];
          };
          rust = pkgs.rust-bin.stable.${rustVersion}.default.override {
            extensions = [ "rustfmt" "clippy" ];
          };
        in
        {
          default = pkgs.mkShell {
            packages = [
              pkgs.go
              pkgs.gopls
              pkgs.gotools
              pkgs.postgresql
              pkgs.nodejs_22
              pkgs.dnsutils
              pkgs.jq
              pkgs.curl
              pkgs.git
              pkgs.minio-client
              pkgs.gcc
              pkgs.pkg-config
              pkgs.openssl
              rust
            ];
            shellHook = ''
              echo "uttt-atproto dev shell"
              echo "  $(go version)"
              echo "  $(psql --version)"
              echo "  node $(node --version)"
              echo "  $(rustc --version)"
              echo "  $(cargo clippy --version)"
            '';
          };
        });
    };
}
