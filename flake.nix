{
  description = "Narvana Node Agent development environment";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs = { self, nixpkgs, flake-utils }:
    flake-utils.lib.eachDefaultSystem (system:
      let
        pkgs = nixpkgs.legacyPackages.${system};
      in
      {
        devShells.default = pkgs.mkShell {
          buildInputs = with pkgs; [
            go
            gopls
            golangci-lint
            protobuf
            protoc-gen-go
            protoc-gen-go-grpc
            attic-client
          ];

          shellHook = ''
            echo ""
            echo "Node Agent development environment ready!"
            echo ""
            echo "Run 'make proto' to generate protobuf code"
            echo "Run 'make test' to run all tests"
            echo ""
          '';
        };
      });
}
