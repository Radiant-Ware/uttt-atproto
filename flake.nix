{
  description = "uttt-atproto dev shell: Go service, Postgres, TypeScript client";

  # Pinned to nixos-25.11 (resolved 2026-12-09) so the toolchain does not drift.
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/b6018f87da91d19d0ab4cf979885689b469cdd41";

  outputs =
    { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" ];
      forAll = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in
    {
      devShells = forAll (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            gopls
            gotools
            postgresql
            nodejs_22
            rustc
            cargo
            rustfmt
            clippy
            gcc
            pkg-config
            openssl
            minio-client
            dnsutils
            openssl
            minio-client
            jq
            curl
            git
          ];
          shellHook = ''
            echo "uttt-atproto dev shell"
            echo "  $(go version)"
            echo "  $(psql --version)"
            echo "  node $(node --version)"
          '';
        };
      });
    };
}
