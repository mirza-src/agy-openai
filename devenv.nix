{ pkgs, ... }:
{
  languages.go.enable = true;

  packages = with pkgs; [
    gopls
    gotools
  ];

  scripts.build.exec = "CGO_ENABLED=0 go build -o agy-openai ./cmd/agy-openai";
  scripts.test.exec = "go test -v ./...";
  scripts.serve.exec = "go run ./cmd/agy-openai \"$@\"";
}
