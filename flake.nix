{
  description = "uttt-atproto dev shell: Go service, Postgres, TypeScript client, Rust actors";

  # Pinned so the toolchain does not drift: nixos-25.11 for everything that is stable
  # enough there, and a pinned nixpkgs-unstable for Rust, because the actor SDK needs a
  # compiler newer than 25.11 ships (it uses `atomic_try_update`, stabilised after 1.91).
  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/b6018f87da91d19d0ab4cf979885689b469cdd41";
    nixpkgs-unstable.url = "github:NixOS/nixpkgs/f13cc2263db2091fb4650f8029eb334455cbde33";
  };

  outputs =
    { self, nixpkgs, nixpkgs-unstable }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" ];
      forAll = f: nixpkgs.lib.genAttrs systems (system: f system);
    in
    {
      devShells = forAll (system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          rust = nixpkgs-unstable.legacyPackages.${system};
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
              rust.rustc
              rust.cargo
              rust.rustfmt
              rust.clippy
            ];
            shellHook = ''
              echo "uttt-atproto dev shell"
              echo "  $(go version)"
              echo "  $(psql --version)"
              echo "  node $(node --version)"
              echo "  $(cargo --version)"
            '';
          };
        });
    };
}
