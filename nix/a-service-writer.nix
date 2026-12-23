{
  lib,
  runCommand,
  writeText,
  runtimePackage,
  workspaceName,
  workspaceRoot,
}:

assert
  lib.isDerivation runtimePackage
  || (lib.isStorePath runtimePackage && builtins.hasContext runtimePackage);
assert builtins.match "[a-z0-9][a-z0-9-]{0,62}" workspaceName != null;
assert builtins.match "/[^\n\r]+" workspaceRoot != null;

let
  runtime = toString runtimePackage;
  fixture = workspaceName == "fixture";
  fixtureA = "/nix/store/k4cyrpi5mq3miki7izpiic9mqlv1sjli-dev-workspace-0.2.0";
  hostSHA256 =
    if fixture then
      "e88db7f99d135389c579580e30246e03fa611cddf47e135feba81906991fab50"
    else
      "fcbf8efbdef45920bd8fd57bb15fe7eb1d7f5241de048a97ddbc17ab7c02a562";
  cliSHA256 =
    if fixture then
      "6dc319b1888025d0a176fbebaff86cdf80f47d2e5f1b0c8acfe3c9cc73ca03de"
    else
      "af2ea832d0e4848c1755da93d52263666d0dc78bbdaca6f7341dc1a15bf13b7e";
  selection = writeText "a-service-writer-selection.json" (
    builtins.toJSON {
      inherit runtime workspaceName workspaceRoot;
    }
  );
in
assert
  if fixture then
    workspaceRoot == "/home/developer/workspace" && runtime == fixtureA
  else
    workspaceRoot != "/home/developer/workspace" && runtime != fixtureA;
runCommand "dev-workspace-a-service-writer" { } ''
  # Match the installed Ruby sources of the supported A package (2555c6c6).
  cd ${runtime}
  sha256sum --strict -c <<'HASHES'
  ${hostSHA256}  libexec/.workspace-host-wrapped
  ${cliSHA256}  libexec/workspace-portal/.dev-session-wrapped
  743a6bc0092f870fd36ab6d161e988d2922a323e697789e9dcaf06ec8a4a00ee  libexec/workspace-session-services.rb
  HASHES

  # Check that the replacement keeps every other detail of A's write protocol.
  sed -n '/^    def write(path, data)$/,/^    end$/p' libexec/workspace-session-services.rb |
    sed -e '/^      raise Error, .*another owner/s/File.stat(parent).uid/stat.uid/' \
        -e '/^      raise Error, .*another owner/i\      stat = File.stat(parent)' \
        -e '/^      File.chmod(0o700, parent)$/i\      # Reapplying the same mode emits an attribute event on a watched directory.' \
        -e 's/^      File.chmod(0o700, parent)$/& unless (stat.mode \& 0o7777) == 0o700/' > "$TMPDIR/expected-write"
  sed -n '/^    def write(path, data)$/,/^    end$/p' ${../libexec/a-service-writer-cli.rb} > "$TMPDIR/actual-write"
  diff -u "$TMPDIR/expected-write" "$TMPDIR/actual-write"

  mkdir -p "$out/bin" "$out/libexec"
  cp ${selection} "$out/libexec/selection.json"
  cp ${../libexec/a-service-writer.rb} "$out/libexec/a-service-writer.rb"

  # Preserve A's interpreter, environment, tool paths and exec semantics.
  for command in dev-session workspace-host; do
    target="$command"
    if [ "$command" = workspace-host ]; then
      target=workspace-auto-archive
    fi
    substitute "bin/$command" "$out/bin/$target" \
      --replace-fail "${runtime}/libexec/workspace-host" "$out/libexec/a-service-writer-host"
  done
  substitute libexec/workspace-host "$out/libexec/a-service-writer-host" \
    --replace-fail "${runtime}/libexec/.workspace-host-wrapped" "$out/libexec/a-service-writer-host.rb"
  substitute libexec/workspace-portal/dev-session "$out/libexec/a-service-writer-cli" \
    --replace-fail "${runtime}/libexec/workspace-portal/.dev-session-wrapped" "$out/libexec/a-service-writer-cli.rb"
  for command in host cli; do
    entry="$out/libexec/a-service-writer-$command.rb"
    if [ "$command" = host ]; then
      source=libexec/.workspace-host-wrapped
      adapter=${../libexec/a-service-writer-host.rb}
    else
      source=libexec/workspace-portal/.dev-session-wrapped
      adapter=${../libexec/a-service-writer-cli.rb}
    fi
    head -n 1 "$source" > "$entry"
    cat "$adapter" >> "$entry"
  done
  chmod +x "$out/bin/"* "$out/libexec/a-service-writer-host" "$out/libexec/a-service-writer-cli" \
    "$out/libexec/a-service-writer-host.rb" "$out/libexec/a-service-writer-cli.rb"
''
