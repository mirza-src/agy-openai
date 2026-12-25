{
  lib,
  buildGoModule,
  makeWrapper,
  antigravity-cli ? null,
  version ? "dev",
}:

buildGoModule {
  pname = "agy-openai";
  inherit version;
  src = ../.;
  subPackages = [ "cmd/agy-openai" ];
  vendorHash = null;

  env.CGO_ENABLED = 0;

  nativeBuildInputs = lib.optionals (antigravity-cli != null) [ makeWrapper ];

  ldflags = [
    "-s"
    "-w"
    "-X main.version=${version}"
  ];

  # subPackages limits buildGoModule's default checkPhase to cmd/agy-openai,
  # so run the full suite across internal packages explicitly.
  checkPhase = ''
    runHook preCheck
    go test ./...
    runHook postCheck
  '';

  postInstall = lib.optionalString (antigravity-cli != null) ''
    wrapProgram "$out/bin/agy-openai" \
      --prefix PATH : "${lib.makeBinPath [ antigravity-cli ]}"
  '';

  meta = with lib; {
    description = "OpenAI-compatible HTTP server backed by the Antigravity CLI (agy)";
    license = licenses.mit;
    mainProgram = "agy-openai";
    platforms = platforms.unix;
  };
}
