{
  pkgs,
  self,
  mkPackage,
  extended ? false,
}:
let
  policy = {
    default = "xhigh";
    simple = "high";
    allowed = [
      "high"
      "xhigh"
    ];
    simple_requires_reason = true;
    followup = "retain";
  };
  lifecycle = {
    startup = "on_demand";
    communication = "lead_mediated";
    reviewer_reuse = "same_change";
  };
  lead = {
    model = "gpt-5.5";
    effort = "xhigh";
    behavior = "team_lead";
    purpose = "lead";
    instructions = "CREATION_LEAD_INSTRUCTIONS: return the fixture reply; do not run tools.";
    lifetime = "session";
    allowed_efforts = [
      "high"
      "xhigh"
    ];
    access = "workspace_write";
    fresh_context = false;
  };
  piTLS = pkgs.runCommand "creation-pi-test-ca" { nativeBuildInputs = [ pkgs.openssl ]; } ''
    mkdir -p "$out"
    openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -subj /CN=Creation-Fixture-CA \
      -keyout "$out/ca.key" -out "$out/ca.crt" >/dev/null 2>&1
    openssl req -newkey rsa:2048 -nodes -subj /CN=api.openai.com \
      -keyout "$out/server.key" -out server.csr >/dev/null 2>&1
    printf 'subjectAltName=DNS:api.openai.com\nextendedKeyUsage=serverAuth\n' > extensions
    openssl x509 -req -in server.csr -CA "$out/ca.crt" -CAkey "$out/ca.key" -CAcreateserial \
      -days 3650 -extfile extensions -out "$out/server.crt" >/dev/null 2>&1
    rm "$out/ca.key"
  '';
  package = mkPackage {
    inherit pkgs;
    piProviderConfig = {
      schema = 1;
      catalog = {
        schema = 1;
        providers = [{ id = "openai"; label = "Builtin fixture"; native_id = "openai"; runtime_config_ref = "builtin"; }];
        accounts = [{ ref = "fixture-account"; provider_id = "openai"; credential_ref = "canonical"; credential_key = "openai"; auth_kind = "api_key"; }];
        models = [{ kind = "physical"; provider_id = "openai"; id = "gpt-4o-mini"; label = "gpt-4o-mini";
          thinking_levels = [ "off" ]; inputs = [ "text" ]; tools = true; evidence_ref = "finite-creation-responses"; }];
        routes = [{ provider_id = "openai"; account_ref = "fixture-account"; model_id = "gpt-4o-mini";
          state = "available"; reason_code = "fixture"; evidence_ref = "finite-creation-responses"; }];
      };
      default = {
        chain = [{ provider_id = "openai"; account_ref = "fixture-account"; model_id = "gpt-4o-mini"; thinking = "off"; }];
        budget = { max_extra_attempts = 0; max_hops = 0; };
        fallback_on = [ ];
      };
    };
    teamConfig = {
      schema_version = 6;
      execution_access = "full_access";
      default_team = "solo";
      default_development_team = "development";
      capacity.required_native_child_threads = 4;
      work_policy = {
        design = policy;
        implementation = policy;
      };
      teams = {
        solo = {
          description = "Creation acceptance solo";
          mode = "solo";
          design_owner = "team_lead";
          service_policy = "unmanaged";
          max_open_agents = 0;
          inherit lifecycle;
          routing = { };
          roles.team_lead = lead;
        };
        development = {
          description = "Creation acceptance retained team";
          mode = "development";
          design_owner = "team_lead";
          service_policy = "non_priority";
          max_open_agents = 2;
          initial_member_counts.reviewer = 2;
          inherit lifecycle;
          routing = {
            design_simple_effort = "high";
            implementer_simple_effort = "high";
            low_risk_review_role = "reviewer";
          };
          roles = {
            team_lead = lead;
            reviewer = lead // {
              effort = "high";
              behavior = "reviewer";
              purpose = "review";
              instructions = "CREATION_MEMBER_INSTRUCTIONS: inspect only when assigned.";
              lifetime = "review_cycle";
              access = "read_only";
              fresh_context = true;
            };
          };
        };
      };
      utilities.verification_watcher = {
        model = "gpt-5.5";
        effort = "low";
        behavior = "verification_watcher";
        lifetime = "operation";
        access = "workspace_write";
        startup = "on_demand";
        max_concurrent = 1;
        required_for = [
          "long_check"
          "ci_wait"
        ];
      };
    };
  };
  # Separate control-plane generation, preserving the exact native package.
  # The later target has a different native path and needs managed maintenance.
  maintenanceControlPlane = package.overrideAttrs (old: {
    pname = old.pname + "-control-plane-fixture";
  });
  maintenanceTarget = package.override (previous: {
    codex = previous.codex.overrideAttrs (old: {
      name = old.name + "-maintenance-fixture";
    });
  });
  python = pkgs.python3.withPackages (p: [
    p.websockets
    p.pyyaml
  ]);
in
pkgs.testers.runNixOSTest {
  # The extended script exceeds Linux's single environment-entry limit. Keep
  # the framework's type/lint checks while passing its exact bytes as a file.
  imports = [
    {
      options.driver = pkgs.lib.mkOption {
        apply = driver: driver.overrideAttrs (old: {
          passAsFile = (old.passAsFile or [ ]) ++ [ "testScript" ];
          buildCommand =
            assert pkgs.lib.hasInfix ''echo -n "$testScript"'' old.buildCommand;
            pkgs.lib.replaceStrings [ ''echo -n "$testScript"'' ] [ ''cat "$testScriptPath"'' ] old.buildCommand;
        });
      };
    }
  ];
  name = "dev-workspace-session-creation${pkgs.lib.optionalString extended "-extended"}";
  nodes.machine = {
    imports = [ self.nixosModules.host ];
    # Public package preparation uses the ordinary flake-enabled Nix CLI.
    nix.settings.experimental-features = [
      "nix-command"
      "flakes"
    ];
    users.users.developer = {
      isNormalUser = true;
      uid = 1000;
      linger = true;
    };
    services.dev-workspaces = {
      enable = true;
      owner = "developer";
      hostName = "workspace.example.test";
      wildcardHost = "*.workspace.example.test";
      piRuntime.enable = true;
      codexInitialProvider = "primary";
      codexProviders =
        map
          (id: {
            inherit id;
            label = "Creation fixture " + id;
            baseURL = "http://127.0.0.1:2455/" + id + "/v1";
            tokenFile = "/home/developer/.local/state/dev-workspaces/codex-homes/fixture/fixture.token";
          })
          [
            "primary"
            "alternate"
          ];
    };
    services.nginx.commonHttpConfig = pkgs.lib.mkAfter ''
      log_format creation_timing escape=json
        '{"msec":"$msec","method":"$request_method","uri":"$uri","status":"$status",'
        '"request_time":"$request_time","protocol":"$server_protocol","connection":"$connection",'
        '"connection_requests":"$connection_requests","request_id":"$request_id",'
        '"upstream_status":"$upstream_status","upstream_connect_time":"$upstream_connect_time",'
        '"upstream_header_time":"$upstream_header_time","upstream_response_time":"$upstream_response_time",'
        '"x_portal_read":"$upstream_http_x_portal_read","server_timing":"$upstream_http_server_timing"}';
    '';
    services.nginx.virtualHosts."*.workspace.example.test".extraConfig = pkgs.lib.mkAfter ''
      access_log /var/log/nginx/creation-timing.jsonl creation_timing;
    '';
    # The native builtin endpoint retains DNS name, TLS verification and API.
    services.nginx.virtualHosts."api.openai.com" = {
      forceSSL = true;
      # Share the portal's address group so API SNI selects the API certificate.
      listen = [
        { addr = "127.0.0.1"; port = 80; }
        { addr = "127.0.0.1"; port = 443; ssl = true; }
      ];
      sslCertificate = "${piTLS}/server.crt";
      sslCertificateKey = "${piTLS}/server.key";
      locations."/" = { proxyPass = "http://127.0.0.1:2455"; extraConfig = "proxy_buffering off;"; };
    };
    security.pki.certificateFiles = [ "${piTLS}/ca.crt" ];
    systemd.services."workspace-pi-session@".environment.NIX_SSL_CERT_FILE = "/etc/ssl/certs/ca-certificates.crt";
    systemd.services."workspace-pi-session@".environment.SSL_CERT_FILE = "/etc/ssl/certs/ca-certificates.crt";
    networking.extraHosts = "127.0.0.1 fixture.workspace.example.test api.openai.com";
    environment.systemPackages = [
      pkgs.git
      pkgs.curl
      pkgs.nodejs
      pkgs.chromium
      python
    ];
    virtualisation = {
      memorySize = 6144;
      diskSize = 4096;
      cores = 4;
      # Public preparation selects prebuilt immutable package installables,
      # without exporting their build-recipe graphs into the guest.
      additionalPaths = [
        package
        pkgs.playwright-driver
        (pkgs.lib.getBin pkgs.openssl)
      ] ++ pkgs.lib.optionals extended [ maintenanceControlPlane maintenanceTarget ];
    };
    system.stateVersion = "26.05";
  };
  testScript = ''
    import hashlib
    import json
    import shlex
    import time
    import uuid

    machine.start()
    machine.wait_for_unit("user@1000.service")
    package = "${package}"
    pi_tls = "${piTLS}"
    tls_openssl = "${pkgs.lib.getBin pkgs.openssl}/bin/openssl"
    extended = ${if extended then "True" else "False"}
    maintenance_packages = {"original": package}${pkgs.lib.optionalString extended '' | {"control": "${maintenanceControlPlane}", "target": "${maintenanceTarget}"}''}
    root = "/home/developer/workspace"
    state = "/home/developer/.local/state/dev-workspaces"
    runtime = "/run/user/1000/dev-workspaces/fixture"
    portal_state = state + "/portal/workspace-" + hashlib.sha256(root.encode()).hexdigest()[:16]
    user_prefix = "runuser -u developer -- env XDG_RUNTIME_DIR=/run/user/1000 "

    def user(command):
        return machine.succeed(user_prefix + "sh -c " + shlex.quote(command))

    def session_source_refusal(action, slug, status, output):
        if action not in ("start", "sync") or type(status) is not int or status != 1 or not isinstance(output, str):
            return False
        refusal = "error: another dev-session command is changing " + slug
        if output in (refusal, refusal + "\n"):
            return True
        lines = output.removesuffix("\n").split("\n")
        prefix = "dev-session retained-start contention: "
        if action != "start" or len(lines) != 2 or lines[1] != refusal or not lines[0].startswith(prefix):
            return False

        def object_without_duplicates(pairs):
            value = {}
            for key, item in pairs:
                if key in value:
                    raise ValueError("duplicate diagnostic field")
                value[key] = item
            return value

        def invalid_constant(value):
            raise ValueError("nonfinite diagnostic value")

        try:
            # The emitter's 8192-byte bound includes the diagnostic newline.
            if len((lines[0] + "\n").encode("utf-8")) > 8192:
                return False
            diagnostic = json.loads(lines[0][len(prefix):], object_pairs_hook=object_without_duplicates,
                parse_constant=invalid_constant)
        except (ValueError, UnicodeError, RecursionError):
            return False
        # Later holder samples are context, never evidence of the original cause.
        return (isinstance(diagnostic, dict) and diagnostic.get("requested") == "EX|NB"
            and diagnostic.get("path") == runtime + "/authority/" + slug + ".lock"
            and diagnostic.get("interpretation") == "subsequent_nonatomic_sample_not_cause")

    def session_source(package_path, slug, *, start=False):
        # Retry only the exact pre-admission refusal for these fixed commands.
        action = "start" if start else "sync"
        argv = [package_path + "/bin/dev-session", action, slug, "--as-is"]
        if start:
            argv += ["--no-attach", "--json"]
        command = user_prefix + "sh -c " + shlex.quote("cd " + root + " && " + shlex.join(argv)) + " 2>&1"
        deadline = time.monotonic() + 20
        attempts = 0
        last = None
        while True:
            remaining = deadline - time.monotonic()
            # The driver takes integer seconds; zero would disable its timeout.
            timeout_seconds = int(remaining)
            if timeout_seconds < 1:
                raise AssertionError((action + " admission deadline", slug, attempts, last))
            attempts += 1
            try:
                status, output = machine.execute(command, timeout=timeout_seconds)
            except Exception as error:
                raise AssertionError((action + " execution failed", slug, attempts, last)) from error
            last = {"status": status, "output": output[-2048:] if isinstance(output, str) else repr(output)[:2048]}
            if time.monotonic() >= deadline:
                raise AssertionError((action + " admission deadline", slug, attempts, last))
            if type(status) is not int or not isinstance(output, str):
                raise AssertionError(("invalid " + action + " result", slug, attempts, last))
            if status == 0:
                return output
            if not session_source_refusal(action, slug, status, output):
                raise AssertionError((action + " failed", slug, attempts, last))
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise AssertionError((action + " admission deadline", slug, attempts, last))
            time.sleep(min(0.25, remaining))

    def session_source_regression():
        slug = "2026-11-24-before"
        refusal = "error: another dev-session command is changing " + slug
        prefix = "dev-session retained-start contention: "
        # Normalized from CI 45348306901: later READ rows do not name the cause.
        diagnostic = {"sample_start": 1.0, "pid": 10, "fd": 8,
            "target": {"major": 0, "minor": 48, "inode": 290},
            "path": runtime + "/authority/" + slug + ".lock", "path_status": "same", "requested": "EX|NB",
            "locks": {"status": "ok", "rows": [{"access": "READ", "pid": 20}, {"access": "READ", "pid": 20}]},
            "holders": [{"pid": 20, "status": "stable"}], "sample_end": 1.01,
            "interpretation": "subsequent_nonatomic_sample_not_cause"}

        def output(value):
            return prefix + json.dumps(value, ensure_ascii=False) + "\n" + refusal + "\n"

        busy = output(diagnostic)
        for action in ("start", "sync"):
            for plain in (refusal, refusal + "\n"):
                assert session_source_refusal(action, slug, 1, plain)
        assert session_source_refusal("start", slug, 1, busy)
        assert session_source_refusal("start", slug, 1, busy.removesuffix("\n"))
        unknown_sample = dict(diagnostic, holders=[], locks={"status": "denied"}, path_status="unknown")
        assert session_source_refusal("start", slug, 1, output(unknown_sample))
        for field, wrong in (("requested", "SH|NB"), ("path", diagnostic["path"] + "-other"),
                ("interpretation", "original_cause")):
            assert not session_source_refusal("start", slug, 1, output(dict(diagnostic, **{field: wrong})))
        for field in ("requested", "path", "interpretation"):
            assert not session_source_refusal("start", slug, 1, output({k: v for k, v in diagnostic.items() if k != field}))
        for action, status, text in (("sync", 1, busy), ("unknown", 1, refusal),
                ("start", True, busy), ("start", "1", busy), ("start", 0, busy), ("start", 2, busy),
                ("start", 1, None), ("start", 1, busy.encode()), ("start", 1, busy + "\n"),
                ("start", 1, busy + "unrelated error\n"), ("start", 1, "unexpected\n" + busy),
                ("start", 1, busy.replace(refusal, refusal + "-other")),
                ("start", 1, prefix + "{}\n" + busy),
                ("start", 1, prefix + "{bad}\n" + refusal),
                ("start", 1, output([])), ("start", 1, output(dict(diagnostic, sample_start=float("nan")))),
                ("start", 1, prefix + '{"requested":"SH|NB",' + json.dumps(diagnostic)[1:] + "\n" + refusal)):
            assert not session_source_refusal(action, slug, status, text), (action, status, text)
        padded = dict(diagnostic, padding="")
        room = 8192 - len((prefix + json.dumps(padded, ensure_ascii=False) + "\n").encode())
        padded["padding"] = "x" * room
        assert session_source_refusal("start", slug, 1, output(padded))
        padded["padding"] += "x"
        assert not session_source_refusal("start", slug, 1, output(padded))
        padded["padding"] = "é" * (room // 2 + 1)
        assert not session_source_refusal("start", slug, 1, output(padded))

        class Clock:
            def __init__(self):
                self.now, self.sleeps = 0, []
            def monotonic(self):
                return self.now
            def sleep(self, delay):
                assert 0 < delay <= 0.25
                self.sleeps.append(delay)
                self.now += delay

        class Commands:
            def __init__(self, results):
                self.results, self.calls = list(results), []
            def execute(self, command, timeout):
                assert type(timeout) is int and 1 <= timeout <= 20
                self.calls.append((command, timeout))
                result = self.results.pop(0)
                if isinstance(result, Exception):
                    raise result
                return result

        def replay(results, *, start=True):
            saved_machine, saved_time = machine, time
            commands, clock = Commands(results), Clock()
            globals().update(machine=commands, time=clock)
            try:
                try:
                    value = session_source("/fixture-package", slug, start=start)
                except AssertionError as error:
                    return None, error, commands, clock
                return value, None, commands, clock
            finally:
                globals().update(machine=saved_machine, time=saved_time)

        success = json.dumps({"slug": slug, "threadId": "original-retained"}) + "\n"
        value, error, commands, clock = replay([(1, refusal), (1, busy), (0, success)])
        assert error is None and value == success and clock.sleeps == [0.25, 0.25]
        assert len(commands.calls) == 3 and len({command for command, _ in commands.calls}) == 1
        value, error, commands, clock = replay([(1, refusal), (0, success)], start=False)
        assert error is None and value == success and len(commands.calls) == 2 and clock.sleeps == [0.25]
        _, error, commands, clock = replay([(1, busy)] * 100)
        assert error.args[0][:3] == ("start admission deadline", slug, 77) and clock.now == 19.25
        for results, start, reason in (([(1, "unknown\n"), (0, success)], True, "start failed"),
                ([(1, busy), (0, success)], False, "sync failed"),
                ([(True, refusal)], True, "invalid start result"),
                ([RuntimeError("transport failed")], True, "start execution failed")):
            _, error, commands, clock = replay(results, start=start)
            assert error.args[0][0] == reason and len(commands.calls) == 1 and not clock.sleeps

    session_source_regression()

    def browser(action, name, **options):
        result = json.loads(user("PLAYWRIGHT_MODULE=${pkgs.playwright-driver} "
            "CHROMIUM_EXECUTABLE=${pkgs.chromium}/bin/chromium "
            "${pkgs.nodejs}/bin/node ${../../test/creation_acceptance_browser.cjs} "
            + action + " " + name + " " + shlex.quote(json.dumps(options))))
        print(json.dumps(result))
        return result

    def checkpoint(name):
        return json.loads(user("cat /tmp/creation-" + name + ".json"))

    def status(name):
        request = checkpoint(name)["requestId"]
        return json.loads(user("curl -fsS --unix-socket " + runtime + "/portal.sock "
            + "http://localhost/api/session-creations/" + request))

    def restart():
        user("systemctl --user kill --signal=SIGKILL --kill-whom=all workspace-portal@fixture.service")
        user("systemctl --user restart workspace-portal@fixture.service")
        machine.wait_until_succeeds(user_prefix + "curl -fsS --unix-socket " + runtime
            + "/portal.sock http://localhost/ >/dev/null")

    def native_json(identity, timeout=None):
        # Retain each complete history through the driver's ordinary file interface.
        filename = "native-read-" + str(uuid.uuid4()) + ".json"
        guest = "/tmp/creation-evidence/" + filename
        target_dir = "native-reads"
        copied = machine.out_dir / target_dir / filename
        command = ["${python}/bin/python", "${../../test/creation_transport.py}",
            "read", runtime + "/app-server.sock", identity]
        if timeout is not None:
            command = ["${pkgs.coreutils}/bin/timeout", str(timeout)] + command
        data = None
        try:
            user("mkdir -p /tmp/creation-evidence && " + shlex.join(command) + " > " + shlex.quote(guest))
            machine.copy_from_machine(guest, target_dir)
            data = copied.read_bytes()
            return json.loads(data)
        except Exception as error:
            print("native JSON file read failed", json.dumps({"identity": identity,
                "guest": guest, "copied": str(copied), "error": type(error).__name__,
                "length": len(data) if data is not None else None,
                "sha256": hashlib.sha256(data).hexdigest() if data is not None else None,
                "position": error.pos if isinstance(error, json.JSONDecodeError)
                    else error.start if isinstance(error, UnicodeDecodeError) else None}))
            raise

    def native(identity):
        return native_json(identity)

    def managed_input(record, text, identity):
        body = json.dumps({"message": text, "clientUserMessageId": identity})
        return json.loads(user("curl -fsS --unix-socket " + runtime + "/portal.sock "
            + "-H 'Origin: https://fixture.workspace.example.test' -H 'Content-Type: application/json' "
            + "--data-binary " + shlex.quote(body) + " http://localhost/api/sessions/" + record["slug"] + "/message"))

    def maintenance_input(record, text, identity, observations):
        body = {"message": text, "clientUserMessageId": identity}
        command = ("curl -sS --max-time 30 --unix-socket " + runtime + "/portal.sock "
            + "-H 'Origin: https://fixture.workspace.example.test' -H 'Content-Type: application/json' "
            + "--write-out '\\n%{http_code}' --data-binary ")
        url = "http://localhost/api/sessions/" + record["slug"] + "/message"
        def request():
            try:
                raw = user(command + shlex.quote(json.dumps(body)) + " " + shlex.quote(url))
                payload, status = raw.rsplit("\n", 1)
                observed = {"status": status, "body": payload}
                observations.append(observed)
                response = json.loads(payload)
                observed["body"] = response
                assert isinstance(response, dict), observations
                return status, response
            except Exception as error:
                observations.append({"failure": str(error)})
                raise AssertionError(("maintenance input transport/JSON failure", observations)) from error
        def accepted(status, response):
            assert (status == "202" and response.get("clientUserMessageId") == identity
                and isinstance(response.get("turnId"), str) and response["turnId"]
                and not response.get("queued") and not response.get("queuedSubmission")), observations
            return response
        status, response = request()
        if status == "202":
            return accepted(status, response)
        # This is one deliberate same-identity attempt, never an automatic retry loop.
        assert (status == "503" and response.get("code") == "message_not_sent"
            and response.get("notSent") is True and response.get("retryable") is False), observations
        body["retry"] = True
        status, response = request()
        return accepted(status, response)

    def held_model_request(marker, text, after=0):
        # Match this turn's exact user text, never the latest unrelated request.
        script = ("import json,runpy; marker=" + repr(marker) + "; text=" + repr(text) + "; "
            + "rows=runpy.run_path('${../../test/creation_model.py}')['request_rows']; "
            + "users=lambda row: [part.get('text') for item in row['body'].get('input',[]) "
            + "if item.get('role')=='user' for part in item.get('content',[]) if part.get('type')=='input_text']; "
            + "matches=[]\nfor row in rows():\n"
            + " if row['index']>" + str(after)
            + " and row['body'].get('model')=='gpt-5.5' and marker in users(row) and text in users(row): matches.append(row['index'])\n"
            + "print(json.dumps(matches))")
        matches = []
        def observed(_last):
            nonlocal matches
            matches = json.loads(user("${python}/bin/python -c " + shlex.quote(script)))
            assert isinstance(matches, list) and all(type(index) is int for index in matches), matches
            assert len(matches) <= 1, {"matchingRequestCount": len(matches)}
            return bool(matches)
        retry(observed)
        return matches[0]

    def advance_model_response(index, marker, text, permits):
        permit = "/tmp/creation-model/release-turn-" + str(index)
        permits.append(permit)
        user("test -e /tmp/creation-model/hold-turn && test ! -e " + shlex.quote(permit)
            + " && touch " + shlex.quote(permit))
        following = held_model_request(marker, text, after=index)
        user("test -e /tmp/creation-model/hold-turn && test ! -e " + shlex.quote(permit))
        return following

    def prefix_proof(record, turn, expected):
        path = (state + "/turn-retries/" + hashlib.sha256(root.encode()).hexdigest() + "/" + record["slug"]
            + "/" + hashlib.sha256(record["threadId"].encode()).hexdigest() + ".json")
        script = ("import json,sqlite3; db=sqlite3.connect('file:' + " + repr(path + ".sqlite") + " + '?mode=ro', uri=True); "
            + "s=json.loads(db.execute('SELECT body FROM retry_state WHERE id=1').fetchone()[0]); m=s['managedTurn']; "
            + "assert m['turn']==" + repr(turn) + " and m['count']==" + str(len(expected)) + "; "
            + "assert s['handled']!=" + repr(turn) + " and s['pending'] is None")
        command = user_prefix + "${python}/bin/python -c " + shlex.quote(script)

        def diagnostic(stage):
            try:
                evidence = "/tmp/creation-evidence/native-prefix-" + str(len(expected)) + "-" + stage + ".json"
                projected = [{"clientId": row["clientId"], "textSha256": hashlib.sha256(row["text"].encode()).hexdigest(),
                              "textLength": len(row["text"].encode())} for row in expected]
                status, output = machine.execute(user_prefix + shlex.join([
                    "${pkgs.coreutils}/bin/timeout", "--kill-after=1s", "10s", "${python}/bin/python",
                    "${../../test/creation_transport.py}", "prefix-diagnostic", runtime + "/app-server.sock",
                    record["threadId"], turn, path, json.dumps(projected), evidence]), timeout=12)
                if status == 0:
                    print(json.dumps({"prefixDiagnostic": stage, "evidence": evidence, "summary": json.loads(output)}))
                else:
                    print(json.dumps({"prefixDiagnostic": stage, "errorType": "Timeout" if status == 124 else "ProcessFailure",
                                      "exitStatus": status}))
            except Exception as error:
                print(json.dumps({"prefixDiagnostic": stage, "errorType": type(error).__name__}))

        try:
            initial_status, _ = machine.execute(command, timeout=10)
        except Exception:
            initial_status = 1
        if initial_status != 0:
            diagnostic("initial")
        try:
            machine.wait_until_succeeds(command)
            return json.loads(user(shlex.join(["${python}/bin/python", "${../../test/creation_transport.py}",
                "items-proof", runtime + "/app-server.sock", record["threadId"], turn, path, json.dumps(expected),
                "/tmp/creation-items-proof.json"])))
        except Exception:
            diagnostic("failure")
            raise

    def naming_proof(name, provider, attempts=1):
        marker = checkpoint(name)["marker"]
        # Keep only matching providers, while validating the complete prefix.
        script = ("import json,runpy; marker=" + repr(marker) + "; "
            + "rows=runpy.run_path('${../../test/creation_model.py}')['request_rows']; routes=[]\n"
            + "for row in rows():\n"
            + " if row['body'].get('model')=='gpt-6-luna' and marker in json.dumps(row['body'].get('input',[])): routes.append(row['provider'])\n"
            + "print(json.dumps(routes))")
        routes = json.loads(user("${python}/bin/python -c " + shlex.quote(script)))
        assert routes == [provider] * attempts, routes

    def proof(name, provider, members=0, sensitive=False, evidence_name=None):
        record = checkpoint(name)
        slug = record["slug"]
        directory = root + "/work/" + slug
        manifest = json.loads(user("${python}/bin/python -c " + shlex.quote(
            "import yaml,json;print(json.dumps(yaml.safe_load(open(" + repr(directory + "/portal.yml") + "))))")))
        assert manifest["codex"]["thread_id"] == record["threadId"], manifest
        assert manifest["creation"]["state"] == "ready", manifest
        if record["kind"] != "fork":
            assert manifest["creation"]["initial_goal_sent"] is True, manifest
        journal_path = root + "/worktrees/.locks/" + slug + ".creation.json"
        if record["kind"] == "fork":
            user("test ! -e " + root + "/worktrees/.locks/" + slug + ".fork.json")
        else:
            journal = json.loads(user("cat " + journal_path))
            assert journal["state"] == "ready", journal
            if record["options"].get("provider"):
                assert journal["provider"] == record["options"]["provider"], journal
        receipt_path = portal_state + "/creations/" + slug + ".json"
        receipt = json.loads(user("cat " + receipt_path))
        assert receipt["receiptId"] == record["receiptId"] and receipt["state"] == "ready", receipt
        evidence_path = portal_state + "/creations/" + slug + "." + record["receiptId"] + ".complete.json"
        evidence = json.loads(user("cat " + evidence_path))
        assert evidence["slug"] == slug and evidence["receiptId"] == record["receiptId"], evidence
        assert evidence["threadId"] == record["threadId"], evidence
        metadata = native(record["threadId"])["thread"]
        assert metadata["modelProvider"] == provider, metadata
        assert metadata["cwd"] == directory, metadata
        assert metadata["model"] == "gpt-5.5" and metadata["reasoningEffort"] == "high", metadata
        assert sum(item.get("type") == "userMessage" and record["marker"] in json.dumps(item)
            for turn in metadata["turns"] for item in turn["items"]) == 1, metadata
        assert len({turn["id"] for turn in metadata["turns"]}) == len(metadata["turns"]), metadata
        roster = json.loads(user("cd " + root + " && " + profile + "/bin/dev-session team list " + slug + " --as-is"))
        saved = roster["roster"]
        retained = saved["members"] or []
        assert len(retained) == members, saved
        assert saved["rootThreadId"] == record["threadId"] and saved["slug"] == slug, saved
        assert saved["leadModel"] == "gpt-5.5" and saved["leadEffort"] == "high", saved
        assert saved["leadInstructions"] == "CREATION_LEAD_INSTRUCTIONS: return the fixture reply; do not run tools.", saved
        identities = [record["threadId"]]
        for member in retained:
            assert member["state"] == "ready", member
            assert member["model"] == "gpt-5.5" and member["reasoningEffort"] == "high", member
            assert member["instructions"] == "CREATION_MEMBER_INSTRUCTIONS: inspect only when assigned.", member
            identities.append(member["threadId"])
            member_native = native(member["threadId"])["thread"]
            assert member_native["modelProvider"] == provider, member_native
            assert member_native["cwd"] == directory, member_native
            assert member_native["projectId"] == member["projectId"], member_native
        assert len(set(identities)) == len(identities), identities
        inventory = native("inventory")
        assert not inventory.get("nextCursor"), inventory
        listed = {item["id"] for item in inventory["data"] if item["cwd"] == directory}
        assert record["threadId"] in listed and listed <= set(identities), inventory
        # Native thread/list omits empty previews, including unassigned members
        # with only the durable developer bootstrap. Read the pinned native
        # database without writes to inventory those identities and orphan starts.
        persisted = json.loads(user("${python}/bin/python -c " + shlex.quote(
            "import json,pathlib,sqlite3; "
            "files=list((pathlib.Path.home()/'.local/state/dev-workspaces/codex-homes/fixture').glob('state_*.sqlite')); "
            "assert len(files)==1,files; "
            "db=sqlite3.connect(files[0].as_uri()+'?mode=ro',uri=True); "
            "print(json.dumps(db.execute('SELECT id FROM threads WHERE cwd=? AND archived=0',"
            + repr((directory,)) + ").fetchall()))")))
        assert {row[0] for row in persisted} == set(identities), persisted
        if sensitive:
            user("git -C " + root + " check-ignore work/" + slug + "/state.md")
        # The real Go ready proof has already passed; retain independent native
        # identities and durable files so a green browser cannot mask duplicates.
        destination = "/tmp/creation-evidence/" + (evidence_name or name)
        user("mkdir -p " + destination + " && cp " + receipt_path + " " + evidence_path + " "
            + directory + "/portal.yml " + destination)
        if record["kind"] != "fork":
            user("cp " + journal_path + " " + destination)
        user("printf %s " + shlex.quote(json.dumps(metadata)) + " > " + destination + "/native.json")
        return {"checkpoint": record, "creation": manifest["creation"], "receipt": receipt, "completion": evidence,
            "team": {key: saved[key] for key in ("slug", "rootThreadId", "presetId", "leadModel", "leadEffort", "leadInstructions")},
            "members": retained, "thread": {key: metadata.get(key) for key in
                ("id", "cwd", "modelProvider", "model", "reasoningEffort", "projectId")},
            "turnIds": [turn["id"] for turn in metadata["turns"]],
            "messages": [(turn["id"], item) for turn in metadata["turns"] for item in turn["items"]
                if item.get("type") == "userMessage"],
            "incarnation": user("stat -Lc '%d:%i' " + directory).strip()}

    # Packaged maintenance acceptance uses the same VM, model and managed team.
    # Generic fixture packages have no profile resource: this is not claim proof.
    profile = state + "/profile"
    native_unit = "workspace-codex@fixture.service"
    portal_unit = "workspace-portal@fixture.service"
    hold = "/tmp/creation-model/hold-turn"
    target_hold = "/tmp/creation-model/hold-target-start"
    target_entered = "/tmp/creation-model/target-start-entered"
    router_unit = "workspace-router.service"
    target_dropin = "/home/developer/.config/systemd/user/" + router_unit + ".d/maintenance-fixture.conf"
    failure_dropin = "/home/developer/.config/systemd/user/" + native_unit + ".d/maintenance-fixture.conf"
    resume_text = "Resume the work paused for the workspace update. Inspect your saved checkpoint, current state and partial effects before retrying any action. Restart an interrupted child only if you decide it is needed."

    def host(arguments):
        command = "cd " + root + " && " + shlex.join([profile + "/bin/workspace-host"] + arguments)
        status, output = machine.execute(user_prefix + "sh -c " + shlex.quote(command) + " 2>/tmp/creation-host.stderr")
        if status != 0:
            _, stderr = machine.execute("cat /tmp/creation-host.stderr")
            raise AssertionError((arguments, status, output, stderr))
        return output

    def native_request(method, **params):
        return json.loads(user(shlex.join(["${python}/bin/python", "${../../test/creation_transport.py}",
            "request", runtime + "/app-server.sock", method, json.dumps(params)])))

    def managed_client_state(record, native, source=None, operation=None, state_name="running"):
        expected = {"workspace": root, "slug": record["slug"], "root": record["threadId"],
            "socket": runtime + "/app-server.sock", "tmuxSocket": runtime + "/tmux.sock",
            "native": native, "state": state_name, "source": source, "operation": operation}
        # Read-only tmux/proc observation; this helper never restores a client.
        command = shlex.join(["${pkgs.coreutils}/bin/env", "PATH=${pkgs.tmux}/bin",
            "${python}/bin/python", "${../../test/creation_transport.py}", "managed-client",
            runtime + "/tmux.sock", record["slug"], json.dumps(expected)])
        return json.loads(machine.wait_until_succeeds(user_prefix + command, timeout=20))

    def recovery_proof(record):
        path = state + "/session-recovery/" + hashlib.sha256(root.encode()).hexdigest() + "/" + record["slug"] + ".json"
        saved = json.loads(user("cat " + shlex.quote(path)))
        assert saved["schema"] == 1 and saved["workspace"] == root and saved["slug"] == record["slug"], saved
        assert saved["thread_id"] == record["threadId"] and saved["socket_path"] == runtime + "/app-server.sock", saved
        assert saved["automatic"] is True and saved["socket_identity"], saved
        current = json.loads(user(shlex.join([package + "/bin/workspace-portal", "recovery", "--operation", "status",
            "--workspace", root, "--user-state-root", state, "--slug", record["slug"],
            "--thread-id", record["threadId"], "--socket", runtime + "/app-server.sock"])))
        assert set(current) == {"held"} and isinstance(current["held"], bool), current
        return {"record": saved, "status": current}

    def public_post(path, body):
        raw = user(shlex.join(["curl", "--max-time", "20", "-sS", "--unix-socket", runtime + "/portal.sock",
            "-H", "Origin: https://fixture.workspace.example.test", "-H", "Content-Type: application/json",
            "--write-out", "\\n%{http_code}", "--data-binary", json.dumps(body), "http://localhost" + path]))
        assert "\n" in raw, ("public POST response framing", path, raw)
        payload, status = raw.rsplit("\n", 1)
        # Preserve refusal bytes before JSON decoding can obscure their reason.
        assert status in ("200", "202"), ("public POST failed", path, status, payload)
        return json.loads(payload)

    def unit_state(unit):
        return dict(line.split("=", 1) for line in user("systemctl --user show " + unit
            + " --property=ActiveState,SubState,MainPID,ControlPID,InvocationID,Result,ExecMainStatus").splitlines())

    def maintenance_status(identity=None):
        response = json.loads(user(shlex.join(["${pkgs.coreutils}/bin/timeout", "10", profile + "/bin/workspace-host",
            "maintenance", "status"] + ([identity] if identity else []))))
        assert response["schema"] == 1, response
        return response.get("operation")

    def maintenance_wait(label, predicate, identity=None, recovering=False, predecessor=None):
        deadline = time.monotonic() + 300
        while time.monotonic() < deadline:
            current = maintenance_status(identity)
            # An accepted launch can still expose the completed predecessor.
            if current and predecessor and current["operationId"] == predecessor:
                assert current["phase"] == "complete", (label, current)
            elif predicate(current):
                return current
            elif current and (current["phase"] in ["complete", "cancelled"]
                    or current["phase"] == "recovery-required" and not recovering):
                raise AssertionError((label, current))
            time.sleep(0.25)
        raise AssertionError((label, "fixture deadline", maintenance_status(identity)))

    def resume_requests(marker):
        script = ("import json,runpy; rows=runpy.run_path('${../../test/creation_model.py}')['request_rows']; "
            + "users=lambda row:[item for item in row['body'].get('input',[]) if item.get('role')=='user']; matches=[]\n"
            + "for row in rows():\n"
            + " if users(row) and " + repr(resume_text) + " in json.dumps(users(row)[-1]) and "
            + repr(marker) + " in json.dumps(row['body'].get('input',[])): matches.append(row['index'])\n"
            + "print(json.dumps(matches))")
        return json.loads(user("${python}/bin/python -c " + shlex.quote(script)))

    def user_texts(metadata):
        return [item for turn in metadata["turns"] for item in turn["items"] if item.get("type") == "userMessage"]

    def continuation_items(thread, client_id):
        return [item for item in user_texts(native(thread)["thread"]) if item.get("clientId") == client_id]

    def package_native_identity(package):
        launcher = user("readlink -f " + package + "/libexec/codex/bin/codex").strip()
        executable = user("readlink -f " + package + "/libexec/codex/libexec/codex/bin/codex").strip()
        user("test -x " + executable)
        digest = user("sha256sum " + executable).split()[0]
        assert len(digest) == 64, digest
        return {"package": package, "launcher": launcher, "executable": executable, "sha256": digest}

    def assert_native_variant(source, target):
        assert all(source[key] != target[key] for key in ("package", "launcher", "executable")), (source, target)
        assert source["sha256"] == target["sha256"], (source, target)

    def switch_start(target, label, pause=2):
        previous = maintenance_status()
        assert not previous or previous["phase"] == "complete", previous
        # Distinct packaged paths require restart; executable bytes stay stock.
        timeout_args = [] if pause is None else ["--pause-timeout", str(pause)]
        expected_pause = 300 if pause is None else pause
        prepared = json.loads(host(["prepare", "--source", maintenance_packages[target],
            "--enable-maintenance"] + timeout_args + ["--json"]))
        assert prepared["source"] == maintenance_packages[target], prepared
        assert prepared["candidatePackage"] == maintenance_packages[target], prepared
        target_native = package_native_identity(prepared["candidatePackage"])
        source_native = package_native_identity(prepared["sourcePackage"])
        assert prepared["candidateCodex"] == target_native["launcher"], prepared
        assert prepared["sourceCodex"] == source_native["launcher"], prepared
        assert_native_variant(source_native, target_native)
        assert prepared["sourcePlansDigest"] != prepared["plansDigest"], prepared
        command_unit = "creation-maintenance-" + label
        # No shell home exports or systemd manager overrides are available.
        user(shlex.join(["systemd-run", "--user", "--unit=" + command_unit, "--property=Type=exec",
            "--property=WorkingDirectory=" + root, "env", "-u", "CODEX_HOME", "-u", "CODEX_SQLITE_HOME",
            "-u", "DEV_WORKSPACE_CODEX_HOME", profile + "/bin/workspace-host", "switch",
            "--source", maintenance_packages[target], "--enable-maintenance"] + timeout_args))
        current = maintenance_wait("new " + label, lambda o: o and
            o["phase"] not in ["cancelled", "recovery-required"] and
            (not previous or o["operationId"] != previous["operationId"]),
            predecessor=previous["operationId"] if previous else None)
        assert current["preparation"]["source"] == prepared["source"], current
        assert current["preparation"]["sourceIdentity"] == prepared["sourceIdentity"], current
        assert current["sourcePackage"] == prepared["sourcePackage"], current
        assert current["candidatePackage"] == maintenance_packages[target], current
        assert current["preparation"]["pauseTimeout"] == expected_pause, current
        assert current["preparation"]["switchOperationId"] == current["operationId"], current
        return current, command_unit + ".service", target_native

    def switch_done(identity, command_unit=None):
        current = maintenance_wait("completed " + identity, lambda o: o and o["phase"] == "complete", identity)
        machine.wait_until_succeeds(user_prefix + "systemctl --user is-active " + portal_unit)
        machine.wait_until_succeeds(user_prefix + "systemctl --user is-active " + native_unit)
        assert current["sourcesStopped"] and current["activationIntent"] and current["continuationsSettled"], current
        assert current["restoration"]["completed"], current
        # Completion may precede the worker process's final return very briefly.
        for unit in ["workspace-maintenance@" + identity + ".service"] + ([command_unit] if command_unit else []):
            machine.wait_until_succeeds(user_prefix + "sh -c " + shlex.quote(
                "test \"$(systemctl --user show " + unit + " -p MainPID --value)\" = 0"))
            state_row = unit_state(unit)
            assert state_row["Result"] == "success" and state_row["ExecMainStatus"] == "0", state_row
        user("mkdir -p /tmp/creation-evidence/maintenance && " + profile + "/bin/workspace-host maintenance status "
            + identity + " > /tmp/creation-evidence/maintenance/" + identity + ".json")
        user("journalctl --user --no-pager -u workspace-maintenance@" + identity
            + ".service > /tmp/creation-evidence/maintenance/" + identity + ".log")
        return current

    def target_barrier(fail=False):
        router = unit_state(router_unit)
        assert router["ActiveState"] == "active" and router["ControlPID"] == "0", router
        user("rm -f " + target_entered)
        if fail:
            path = failure_dropin
            contents = "[Service]\nExecStart=\nExecStart=${pkgs.coreutils}/bin/false\nRestart=no\n"
        else:
            path = target_dropin
            user("touch " + target_hold)
            command = ("echo \"$MAINPID\" \"$INVOCATION_ID\" > " + target_entered
                + "; while test -e " + target_hold + "; do sleep 0.1; done")
            contents = "[Service]\nTimeoutStartSec=150s\nExecStartPost=${pkgs.coreutils}/bin/timeout 120 ${pkgs.runtimeShell} -c " + shlex.quote(command) + "\n"
        user("mkdir -p " + shlex.quote(path.rsplit("/", 1)[0]))
        user("printf %s " + shlex.quote(contents) + " > " + shlex.quote(path))
        user("systemctl --user daemon-reload")
        # Only _activate's existing synchronous try-restart may enter this hold.
        assert unit_state(router_unit) == router, "router restarted before target activation"
        return router

    def release_target():
        # Only this fixture's marker/drop-ins; never a source portal resurrection.
        user("rm -f " + target_hold + " " + target_dropin + " " + failure_dropin + " && systemctl --user daemon-reload")

    def retained_state(record, queue, goal, before, queue_text):
        thread = native(record["threadId"])["thread"]
        assert thread["id"] == before["id"] and thread["cwd"] == before["cwd"], thread
        assert {t["id"] for t in before["turns"]} <= {t["id"] for t in thread["turns"]}, thread
        queued = native_request("thread/queue/list", threadId=record["threadId"])
        assert queued.get("nextCursor") is None, queued
        def canonical_text(parts):
            assert isinstance(parts, list) and parts, parts
            assert all(isinstance(part, dict) and part.get("type") == "text"
                and isinstance(part.get("text"), str) for part in parts), parts
            return "\n".join(part["text"] for part in parts)
        assert isinstance(queue.get("id"), str) and queue["id"], queue
        assert isinstance(queue.get("clientUserMessageId"), str) and queue["clientUserMessageId"], queue
        assert isinstance(queue_text, str) and queue_text, queue_text
        assert canonical_text(queue.get("input")) == queue_text, queue
        rows = [row for row in queued["data"] if row.get("id") == queue["id"]]
        consumed = [(turn, item) for turn in thread["turns"] for item in turn["items"]
            if item.get("type") == "userMessage" and item.get("clientId") == queue["clientUserMessageId"]]
        assert len(rows) + len(consumed) == 1, (queued, consumed)
        if rows:
            assert rows[0].get("clientUserMessageId") == queue["clientUserMessageId"], rows
            assert canonical_text(rows[0].get("input")) == queue_text, rows
        else:
            turn, item = consumed[0]
            assert isinstance(turn.get("id"), str) and turn["id"], turn
            assert isinstance(item.get("id"), str) and item["id"], item
            assert canonical_text(item.get("content")) == queue_text, item
        current_goal = native_request("thread/goal/get", threadId=record["threadId"])["goal"]
        assert current_goal["threadId"] == record["threadId"] and current_goal["objective"] == goal["objective"], current_goal
        assert current_goal.get("id") == goal.get("id"), current_goal
        if current_goal.get("status") != "active":
            try:
                # Returned array order does not establish native turn recency.
                turns = thread["turns"]
                last = len(turns) - 1
                failed = next((index for index in range(last, -1, -1) if turns[index].get("status") == "failed"), -1)
                def turn_evidence(index):
                    if index < 0:
                        return None
                    turn = turns[index]
                    error = json.dumps(turn.get("error"))
                    return {"arrayIndex": index, "id": turn.get("id"), "status": turn.get("status"),
                        "errorAvailable": "error" in turn, "errorJson": error[:1000], "errorTruncated": len(error) > 1000}
                fields = ("id", "threadId", "objective", "status", "tokenBudget", "tokensUsed",
                    "timeBudgetSeconds", "timeUsedSeconds", "createdAt", "updatedAt")
                print(json.dumps({"retainedGoalFailure": {"threadId": thread["id"],
                    "savedGoal": {key: goal[key] for key in fields if key in goal},
                    "currentGoal": {key: current_goal[key] for key in fields if key in current_goal},
                    "turnCount": len(turns), "turnOrder": "returned-array", "recency": "unavailable",
                    "returnedLastTurn": turn_evidence(last),
                    "returnedLastFailedTurn": turn_evidence(failed) if failed != last else None,
                    "failedTurnSameAsLast": failed >= 0 and failed == last}}))
            except Exception as diagnostic_error:
                try:
                    print(json.dumps({"retainedGoalDiagnosticUnavailable": type(diagnostic_error).__name__}))
                except Exception:
                    pass
        assert current_goal["status"] == "active", current_goal
        return {"queue": queued, "goal": current_goal, "threadId": thread["id"]}

    def maintenance_model_hold(rules, install=False):
        # Atomic publication and exact-content removal keep this case's ownership.
        script = ("import json,pathlib; p=pathlib.Path('/tmp/creation-model/hold-maintenance.json'); rules="
            + repr(rules) + "\n")
        if install:
            script += ("assert not p.exists(), 'maintenance hold already owned'\n"
                "temporary=p.with_suffix('.tmp'); temporary.write_text(json.dumps(rules)); temporary.replace(p)\n")
        else:
            script += "if p.exists():\n assert json.loads(p.read_text())==rules, 'maintenance hold owner changed'\n p.unlink()\n"
        user("${python}/bin/python -c " + shlex.quote(script))

    def maintenance_model_requests(rules, ready=False):
        script = ("import json,runpy; rules=" + repr(rules) + "; "
            + "helpers=runpy.run_path('${../../test/creation_model.py}'); match=helpers['maintenance_request_matches']; "
            + "parts=lambda row:[part.get('text') for item in row['body'].get('input',[]) "
            + "if item.get('role')=='user' for part in item.get('content',[]) "
            + "if part.get('type')=='input_text' and isinstance(part.get('text'),str)]; "
            + "metadata=lambda row:row['body'].get('client_metadata') if isinstance(row['body'].get('client_metadata'),dict) else {}; "
            + "project=lambda row,rule:{'index':row['index'],'model':row['body'].get('model'),"
            + "'threadId':metadata(row).get('thread_id'),"
            + "'turnId':metadata(row).get('turn_id'),"
            + "'exactParts':sum(text==rule['marker'] for text in parts(row)),"
            + "'markerLines':sum(text.splitlines().count(rule['marker']) for text in parts(row))}; "
            + "matches=[[] for rule in rules]; candidates=[[] for rule in rules]; count=0; maximum=0\n"
            + "for row in helpers['request_rows']():\n"
            + " count+=1; maximum=max(maximum,row['index'])\n"
            + " for i,rule in enumerate(rules):\n"
            + "  if match(row['body'],rule['threadId'],rule['marker']): matches[i].append(project(row,rule))\n"
            + "  if any(rule['marker'] in text.splitlines() for text in parts(row)) or metadata(row).get('thread_id')==rule['threadId']:\n"
            + "   candidates[i].append(project(row,rule)); candidates[i]=candidates[i][-20:]\n"
            + "print(json.dumps({'completeRows':count,'maxIndex':maximum,'matches':matches,'candidates':candidates}))")
        command = "${python}/bin/python -c " + shlex.quote(script)
        summary = {}
        def observed(_last):
            nonlocal summary
            summary = json.loads(user(command))
            assert (isinstance(summary, dict) and set(summary) == {"completeRows", "maxIndex", "matches", "candidates"}
                and type(summary["completeRows"]) is int and type(summary["maxIndex"]) is int
                and isinstance(summary["matches"], list) and isinstance(summary["candidates"], list)
                and len(summary["matches"]) == len(rules) and len(summary["candidates"]) == len(rules)
                and all(isinstance(rows, list) for rows in summary["matches"] + summary["candidates"])
                and all(isinstance(row, dict) and set(row) == {"index", "model", "threadId", "turnId", "exactParts", "markerLines"}
                    and all(type(row[key]) is int for key in ("index", "exactParts", "markerLines"))
                    for rows in summary["matches"] + summary["candidates"] for row in rows)), summary
            assert all(len(rows) <= 1 for rows in summary["matches"]), summary
            return all(len(rows) == 1 for rows in summary["matches"])
        if ready:
            retry(observed)
        else:
            observed(False)
        return summary

    def maintenance_member_snapshot(record, member, assignment_id, marker):
        expected_marker = marker + "_member"
        envelope = ("Team assignment from lead to " + member["address"] + ":\n\n" + expected_marker
            + "\n\nSend results or blocking questions to lead with report_to_lead. Use a new message_id for each message; reuse it only to retry that message.")
        snapshot = {"root": record["threadId"], "member": member["address"], "threadId": member["threadId"],
            "assignmentId": assignment_id, "marker": expected_marker,
            "envelopeSha256": hashlib.sha256(envelope.encode()).hexdigest()}
        def text_matches(text):
            if not isinstance(text, str):
                raise ValueError("message text unavailable")
            return {"envelopeExact": text == envelope, "markerLine": expected_marker in text.splitlines()}
        try:
            queued: list[dict[str, object]] = json.loads(user(shlex.join(["curl", "--max-time", "20", "-fsS", "--unix-socket",
                runtime + "/portal.sock", "http://localhost/codex/conversations/" + record["slug"] + "~" + member["address"] + "/queue"])))
            assert isinstance(queued, list), "queue is not a list"
            rows = []
            for index, row in enumerate(queued):
                assert isinstance(row, dict), "queue entry malformed"
                assert isinstance(row["id"], str) and isinstance(row["clientUserMessageId"], str), "queue identity malformed"
                rows.append({"order": index, "id": row["id"], "clientId": row["clientUserMessageId"],
                    "assignmentExact": row["clientUserMessageId"] == assignment_id, **text_matches(row["text"])})
            snapshot["queue"] = {"available": True, "entries": rows}
        except Exception as error:
            snapshot["queue"] = {"available": False, "error": type(error).__name__}
        try:
            thread = native_json(member["threadId"], timeout=10)["thread"]
            assert (isinstance(thread["id"], str) and isinstance(thread["turns"], list)
                and isinstance(thread["status"], (str, dict))), "native thread malformed"
            turns = []
            for turn in thread["turns"]:
                assert (isinstance(turn["id"], str) and isinstance(turn["status"], str)
                    and isinstance(turn["items"], list)), "native turn malformed"
                items = []
                for item in turn["items"]:
                    if item.get("type") != "userMessage":
                        continue
                    texts = [part["text"] for part in item["content"] if part.get("type") == "text"]
                    matches = [text_matches(text) for text in texts]
                    if item.get("clientId") == assignment_id or any(row["markerLine"] for row in matches):
                        items.append({"id": item["id"], "clientId": item.get("clientId"),
                            "assignmentExact": item.get("clientId") == assignment_id,
                            "envelopeExact": texts == [envelope], "markerLine": any(row["markerLine"] for row in matches)})
                error = turn["error"]
                if error is not None:
                    assert isinstance(error, dict), "native error malformed"
                    error = {key: str(error[key])[:256] for key in ("message", "codexErrorInfo", "additionalDetails") if key in error}
                turns.append({"id": turn["id"], "status": turn["status"], "error": error, "assignmentItems": items})
            snapshot["native"] = {"available": True, "threadId": thread["id"],
                "identityMatches": thread["id"] == member["threadId"], "status": thread["status"], "turns": turns}
        except Exception as error:
            snapshot["native"] = {"available": False, "error": type(error).__name__}
        try:
            path = state + "/session-recovery/" + hashlib.sha256(root.encode()).hexdigest() + "/" + record["slug"] + ".json"
            script = ("import json,pathlib,os,stat; saved=json.load(open(" + repr(path) + ")); "
                + "s=os.stat(" + repr(runtime + "/app-server.sock") + "); "
                + "assert stat.S_ISSOCK(s.st_mode), 'endpoint is not a socket'; "
                + "boot=pathlib.Path('/proc/sys/kernel/random/boot_id').read_text().strip(); "
                + "epoch=f'{boot}:{s.st_dev}:{s.st_ino}:{s.st_ctime_ns//1000000000}:{s.st_ctime_ns%1000000000}'; "
                + "print(json.dumps({'saved':saved,'epoch':epoch}))")
            permission = json.loads(user(shlex.join(["${pkgs.coreutils}/bin/timeout", "10", "${python}/bin/python", "-c", script])))
            saved = permission["saved"]
            assert isinstance(permission["epoch"], str) and permission["epoch"], "current socket epoch unavailable"
            assert saved["schema"] == 1 and isinstance(saved["automatic"], bool), "recovery shape malformed"
            assert isinstance(saved["active_threads"], list) and all(isinstance(value, str) for value in saved["active_threads"]), "active threads malformed"
            assert all(isinstance(saved[key], str) and saved[key] for key in ("workspace", "slug", "thread_id", "socket_path", "socket_identity")), "recovery identity malformed"
            snapshot["permission"] = {"available": True, "workspace": saved["workspace"], "slug": saved["slug"],
                "root": saved["thread_id"], "socket": saved["socket_path"], "savedEpoch": saved["socket_identity"],
                "currentEpoch": permission["epoch"], "automatic": saved["automatic"],
                "activeThreads": saved["active_threads"], "memberActive": member["threadId"] in saved["active_threads"],
                "identityMatches": saved["workspace"] == root and saved["slug"] == record["slug"]
                    and saved["thread_id"] == record["threadId"] and saved["socket_path"] == runtime + "/app-server.sock",
                "epochMatches": saved["socket_identity"] == permission["epoch"]}
        except Exception as error:
            snapshot["permission"] = {"available": False, "error": type(error).__name__}
        return snapshot

    def maintenance_case(label, target, cooperative=False, stop=False, fail=False):
        record = checkpoint("automatic")
        # Source setup only: registration may have left this idle terminal
        # behind a native-restart recovery hold. Start clears that hold after
        # reconciliation, so sync again to launch the source client. Target
        # restoration below must still be independently observed.
        session_source(profile, record["slug"], start=True)
        session_source(profile, record["slug"])
        source_package = user("readlink -f " + profile).strip()
        source_native = package_native_identity(source_package)
        assert user("readlink -f " + state + "/codex/current/bin/codex").strip() == source_native["launcher"]
        source_client = managed_client_state(record, source_native["executable"])
        failed_client = None
        roster = json.loads(user("cd " + root + " && " + profile + "/bin/dev-session team list " + record["slug"] + " --as-is"))["roster"]
        member = next(row for row in roster["members"] if row["state"] == "ready")
        before = native(record["threadId"])["thread"]
        source_service = unit_state(native_unit)
        source_socket = user("stat -Lc '%d:%i' " + runtime + "/app-server.sock").strip()
        marker = "CREATION_MAINTENANCE_" + label + "_" + str(uuid.uuid4())
        client_id, assignment_id = str(uuid.uuid4()), str(uuid.uuid4())
        rules = [{"threadId": record["threadId"], "marker": marker},
            {"threadId": member["threadId"], "marker": marker + "_member"}]
        user("test ! -e " + hold)
        maintenance_model_hold(rules, install=True)
        setup = {"root": record["threadId"], "clientId": client_id, "member": member["address"],
            "memberThread": member["threadId"], "assignmentId": assignment_id, "rules": rules}
        fault_installed = False
        try:
            try:
                setup["inputResponses"] = []
                receipt = maintenance_input(record, marker, client_id, setup["inputResponses"])
                setup["receipt"] = receipt
                assert receipt["turnId"] and receipt["clientUserMessageId"] == client_id, receipt
                assignment = public_post("/api/sessions/" + record["slug"] + "/team", {"action": "assign", "from": "lead",
                    "to": member["address"], "message": marker + "_member", "messageId": assignment_id})
                roster = assignment["roster"]
                member = next(row for row in roster["members"] if row["address"] == member["address"])
                setup["returnedMember"] = {"address": member.get("address"), "threadId": member.get("threadId")}
                try:
                    setup["memberAfterAssignment"] = maintenance_member_snapshot(record,
                        {"address": setup["member"], "threadId": setup["memberThread"]}, assignment_id, marker)
                except Exception as snapshot_error:
                    setup["memberAfterAssignment"] = {"available": False, "error": type(snapshot_error).__name__}
                print("maintenance member after assignment", json.dumps(setup["memberAfterAssignment"]))
                assert member["threadId"] == rules[1]["threadId"], {"address": member["address"],
                    "expectedThread": rules[1]["threadId"], "observedThread": member["threadId"]}
                root_turn = receipt["turnId"]
                setup["rootTurn"] = root_turn
                root_index = held_model_request(marker, marker)
                selected = maintenance_model_requests(rules, ready=True)
                root_request, member_request = [rows[0] for rows in selected["matches"]]
                setup["requests"] = selected
                assert root_request["index"] == root_index, selected
                assert root_request["threadId"] == record["threadId"] and root_request["turnId"] == root_turn, selected
                member_thread = native(member["threadId"])["thread"]
                member_turn = next(t["id"] for t in member_thread["turns"] if t["status"] == "inProgress")
                setup["rootTurn"], setup["memberTurn"] = root_turn, member_turn
                assert member_request["threadId"] == member["threadId"] and member_request["turnId"] == member_turn, selected
                print("maintenance request admission", json.dumps(setup))
            except Exception as error:
                try:
                    setup["memberOnFailure"] = maintenance_member_snapshot(record,
                        {"address": setup["member"], "threadId": setup["memberThread"]}, assignment_id, marker)
                    print("maintenance member on failure", json.dumps(setup["memberOnFailure"]))
                except Exception as snapshot_error:
                    print("maintenance member snapshot unavailable", type(snapshot_error).__name__)
                try:
                    print("maintenance request admission failed", str(error), json.dumps(setup),
                        json.dumps(maintenance_model_requests(rules)))
                except Exception as diagnostic_error:
                    print("maintenance request diagnostic unavailable", str(diagnostic_error), json.dumps(setup))
                raise
            queue_id = str(uuid.uuid4())
            queue = native_request("thread/queue/add", threadId=record["threadId"], clientUserMessageId=queue_id,
                input=[{"type": "text", "text": marker + "_queue"}])["queuedSubmission"]
            assert queue["id"] and queue["clientUserMessageId"] == queue_id, queue
            native_request("thread/goal/set", threadId=record["threadId"], objective=marker + " goal", status="active", origin="user")
            goal = native_request("thread/goal/get", threadId=record["threadId"])["goal"]
            fault_installed = True
            barrier_source = target_barrier(fail)
            # The finite Stop/cooperative window belongs to this fixture only.
            operation, command_unit, target_native = switch_start(target, label, pause=30 if cooperative or stop else 2)
            assert operation["sourcePackage"] == source_native["package"], operation
            assert_native_variant(source_native, target_native)
            identity = operation["operationId"]
            captured = {p["thread"]: p for p in operation["participants"]}
            assert captured[record["threadId"]]["sourceTurn"] == root_turn, operation
            assert captured[member["threadId"]]["sourceTurn"] == member_turn, operation
            assert captured[member["threadId"]]["member"] == member["address"], operation
            if stop:
                public_post("/codex/conversations/" + record["slug"] + "~" + member["address"] + "/interrupt", {})
                operation = maintenance_wait("public Stop saved", lambda o: o and any(
                    p["thread"] == member["threadId"] and p["stopRevision"] > 0 for p in o["participants"]), identity)
                assert unit_state(portal_unit)["ActiveState"] == "active", operation
                assert not operation["sourcesStopped"], operation
            if cooperative:
                maintenance_wait("pause notices accepted", lambda o: o and all(p["noticeDisposition"] == "accepted"
                    for p in o["participants"] if p["thread"] in captured), identity)
                maintenance_model_hold(rules)
            if fail:
                operation = maintenance_wait("fixture target startup failed", lambda o: o and o["phase"] == "recovery-required",
                    identity, recovering=True)
                assert operation["activationIntent"] and operation["sourcesStopped"], operation
                assert user("readlink -f " + profile).strip() == target_native["package"]
                assert operation["activationNative"] == target_native["launcher"], operation
                assert all(p["continuationDisposition"] == "pending" for p in operation["participants"]), operation
                assert unit_state(portal_unit)["ActiveState"] == "inactive"
                assert unit_state(native_unit)["ActiveState"] == "failed"
                assert not resume_requests(marker), "resume input before successful recovery"
                failed_client = managed_client_state(record, target_native["executable"], source_client, operation, "stopped")
                # The failed switch command and worker must have returned before
                # recovery is requested under the same durable operation UUID.
                for unit in [command_unit, "workspace-maintenance@" + identity + ".service"]:
                    machine.wait_until_succeeds(user_prefix + "sh -c " + shlex.quote(
                        "test \"$(systemctl --user show " + unit + " -p MainPID --value)\" = 0"))
                    assert unit_state(unit)["Result"] != "success", unit_state(unit)
                saved_invocation = operation["workerInvocation"]
                release_target()
                barrier_source = target_barrier()
                host(["maintenance", "recover", identity])
                operation = maintenance_wait("same operation recovering", lambda o: o and o["workerInvocation"] != saved_invocation,
                    identity, recovering=True)
            def target_ready(current):
                result, _ = machine.execute(user_prefix + "test -s " + target_entered
                    + " && test -S " + runtime + "/app-server.sock", timeout=5)
                return current and result == 0
            operation = maintenance_wait("owned target startup barrier", target_ready, identity)
            target_service = unit_state(native_unit)
            router = unit_state(router_unit)
            entered = user("cat " + target_entered).split()
            assert router["ActiveState"] == "activating" and entered == [router["MainPID"], router["InvocationID"]], router
            assert router["InvocationID"] != barrier_source["InvocationID"], router
            assert target_service["ActiveState"] == "active" and target_service["ControlPID"] == "0", target_service
            assert int(target_service["MainPID"]) > 0 and target_service["InvocationID"] != source_service["InvocationID"], target_service
            assert operation["activationPackage"] == target_native["package"], operation
            assert operation["activationNative"] == target_native["launcher"], operation
            assert user("readlink /proc/" + target_service["MainPID"] + "/exe").strip() == target_native["executable"]
            assert user("stat -Lc '%d:%i' " + runtime + "/app-server.sock").strip() != source_socket
            assert user("readlink -f " + profile).strip() == target_native["package"]
            assert operation["sourcesStopped"] and operation["activationIntent"] and not operation["continuationsSettled"], operation
            user("test ! -e /proc/" + source_service["MainPID"])
            assert unit_state(portal_unit)["ActiveState"] == "inactive"
            for p in operation["participants"]:
                assert not continuation_items(p["thread"], p["continuationId"]), p
            barrier_clock = time.monotonic()
            stopped_client = managed_client_state(record, target_native["executable"], source_client, operation, "stopped")
            held_state = retained_state(record, queue, goal, before, marker + "_queue")
            source = native(record["threadId"])["thread"]
            source_status = next(t["status"] for t in source["turns"] if t["id"] == root_turn)
            assert source_status == ("completed" if cooperative else "interrupted"), source
            member_history = native(member["threadId"])["thread"]
            member_status = next(t["status"] for t in member_history["turns"] if t["id"] == member_turn)
            assert member_status == ("completed" if cooperative else "interrupted"), member_history
            # Source completion/interruption comes from actual retained native history.
            # Serial native history/queue/goal reads include connection setup
            # and evidence exports. Keep inspection bounded inside the hold.
            assert time.monotonic() - barrier_clock < 80, "bounded target inspection exceeded fixture budget"
            assert unit_state(router_unit)["ActiveState"] == "activating", "target barrier expired before release"
            release_target()
            fault_installed = False
            maintenance_model_hold(rules)
            completed = switch_done(identity, None if fail else command_unit)
            restored_client = managed_client_state(record, target_native["executable"], source_client, completed)
            for p in completed["participants"]:
                items = continuation_items(p["thread"], p["continuationId"])
                stopped = stop and p["thread"] == member["threadId"]
                assert p["continuationDisposition"] == ("suppressed" if stopped else "accepted"), p
                assert len(items) == (0 if stopped else 1), (p, items)
                if items:
                    assert resume_text in json.dumps(items[0]), items
            # Exhaust the prefix even after a match, so later corruption is fatal.
            resume_script = ("import json,runpy; rows=runpy.run_path('${../../test/creation_model.py}')['request_rows']; found=False\n"
                + "for row in rows():\n"
                + " if " + repr(resume_text) + " in json.dumps(row['body'].get('input',[])) and "
                + repr(marker) + " in json.dumps(row['body'].get('input',[])): found=True\n"
                + "print(json.dumps(found))")
            def resume_observed(_last):
                found = json.loads(user("${python}/bin/python -c " + shlex.quote(resume_script)))
                assert type(found) is bool, found
                return found
            retry(resume_observed)
            assert resume_requests(marker), "native resume input not observed by the existing model"
            assert json.loads(user("cd " + root + " && " + profile + "/bin/dev-session team list " + record["slug"] + " --as-is"))["roster"] == roster
            retained_state(record, queue, goal, before, marker + "_queue")
            # Re-running public recover on a completed UUID must not duplicate resume.
            expected = {p["thread"]: len(continuation_items(p["thread"], p["continuationId"])) for p in completed["participants"]}
            host(["maintenance", "recover", identity])
            replayed = switch_done(identity)
            replay_client = managed_client_state(record, target_native["executable"], source_client, replayed)
            assert replay_client["client"] == restored_client["client"], "completed recovery replaced the restored client"
            assert {p["thread"]: len(continuation_items(p["thread"], p["continuationId"])) for p in completed["participants"]} == expected
            user("printf %s " + shlex.quote(json.dumps({"heldState": held_state, "sourceStatus": source_status,
                "memberSourceStatus": member_status, "sourceService": source_service, "targetService": target_service,
                "clientSource": source_client, "clientStopped": stopped_client, "clientFailure": failed_client,
                "clientRestored": restored_client, "clientReplay": replay_client,
                "routerBarrier": router, "targetNative": target_native, "operationId": identity,
                "requestAdmission": setup}))
                + " > /tmp/creation-evidence/maintenance/" + label + ".json")
            # Preservation is proved above. Quiesce this case's retained goal
            # before the next case sends into the same conversation: a goal
            # continuation can otherwise finish between observation and steer.
            native_request("thread/goal/set", threadId=record["threadId"],
                objective=goal["objective"], status="paused", origin="user")
            for thread_id in (record["threadId"], member["threadId"]):
                def settled(_last):
                    thread = native(thread_id)["thread"]
                    return all(turn["status"] != "inProgress" for turn in thread["turns"])
                retry(settled)
        finally:
            maintenance_model_hold(rules)
            if fault_installed:
                release_target()

    def pi_proof(name):
        record = checkpoint(name)
        slug, request_id = record["slug"], record["requestId"]
        load = lambda path: json.loads(user("cat " + shlex.quote(path)))
        receipt_path = portal_state + "/creations/" + slug + ".json"
        receipt = load(receipt_path)
        journal_path = root + "/worktrees/.locks/" + slug + ".creation.json"
        journal = load(journal_path)
        completion_path = portal_state + "/creations/" + slug + "." + receipt["receiptId"] + ".complete.json"
        completion = load(completion_path)
        preparation_paths = json.loads(user("${python}/bin/python -c " + shlex.quote("import json,pathlib; base=pathlib.Path(" + repr(portal_state) + "); print(json.dumps([str(p) for name in ['session-preparations','session-preparation-mappings'] for p in [base/name/" + repr(request_id + ".json") + "] if p.exists()]))")))
        assert len(preparation_paths) == 1, preparation_paths
        prep_path = preparation_paths[0]
        preparation = load(prep_path)
        assert preparation["schema"] == preparation["inputVersion"] == 3 and preparation["requestId"] == request_id, preparation
        if "snapshot" in preparation:
            assert preparation["snapshot"]["input"]["backend"] == "pi" and preparation["snapshot"]["input"]["rawPrompt"] == record["marker"]
        else:
            assert preparation["state"] == "terminal" and preparation["terminal"] == "ready" and preparation["inputDigest"], preparation
        assert preparation["receiptId"] == receipt["receiptId"] == journal["receipt_id"] == completion["receiptId"] == record["receiptId"]
        assert receipt["schema"] == journal["schema"] == completion["schema"] == 4
        assert receipt["state"] == journal["state"] == "ready"
        assert receipt["request"]["goal"] == record["marker"] and journal["goal_sha256"] == hashlib.sha256(record["marker"].encode()).hexdigest()
        provider_configuration = load(package + "/share/dev-workspace/pi-providers.json")
        assert receipt["pi"]["selection"]["policy"]["default"]["selection"] == provider_configuration["default"]
        assert receipt["pi"]["selection"]["catalog_digest"] == journal["provider_selection"]["catalog_digest"]
        literal = receipt["directTeam"]["leadInstructions"]
        assert literal == "CREATION_LEAD_INSTRUCTIONS: return the fixture reply; do not run tools."
        assert receipt["directTeam"]["id"] == "solo" and receipt["directTeam"]["roles"] == ["lead"] and not receipt["directTeam"]["members"]
        workspace_hash = hashlib.sha256(root.encode()).hexdigest()
        binding_path = state + "/session-backends/" + workspace_hash + "/" + slug + ".json"
        binding = load(binding_path)
        incarnation = binding["session_incarnation"]
        assert incarnation == journal["session_incarnation"] == receipt["pi"]["sessionIncarnation"]
        native = journal["native"]["native_id"]
        assert native == completion["nativeId"] == binding["conversations"][0]["native_id"]
        native_root = state + "/pi-runtime/" + workspace_hash + "/" + slug + "/" + incarnation
        runtime_path = native_root + "/runtime.json"
        runtime_record = load(runtime_path)
        assert runtime_record["Schema"] == 1, runtime_record
        start = runtime_record["Start"]
        assert start["AppStorePath"] == package and start["ProfilePath"] == profile and start["RequestID"] == journal["initial_input_id"]
        assert start["ProfileGeneration"] and user("readlink -f " + profile).strip() == package
        lead = binding["conversations"][0]
        member_root = native_root + "/members/lead/" + lead["incarnation"]
        mapping_path = member_root + "/conversation.json"
        mapping = load(mapping_path)
        assert mapping["Instructions"] == literal and mapping["Conversation"]["NativeID"] == native
        assert mapping["Settings"]["Provider"] == "openai" and mapping["Settings"]["Model"] == "gpt-4o-mini" and mapping["Settings"]["Thinking"] == "off"
        submissions = json.loads(user("${python}/bin/python -c " + shlex.quote("import json,pathlib;print(json.dumps([json.loads(p.read_text()) for p in pathlib.Path(" + repr(member_root + "/submissions") + ").glob('*.json')]))")))
        original = [row for row in submissions if row["Ref"]["OperationID"] == journal["initial_input_id"]]
        assert len(original) == 1 and original[0]["Phase"] == "Accepted" and original[0]["Witness"]
        assert original[0]["Input"]["Message"] == record["marker"]
        history = json.loads(user("${python}/bin/python -c " + shlex.quote("import json;print(json.dumps([json.loads(line) for line in open(" + repr(mapping["HistoryFile"]) + ") if line.strip()]))")))
        users = [entry for entry in history if entry.get("type") == "message" and entry["message"]["role"] == "user"]
        assert sum(entry["message"]["content"] == [{"type": "text", "text": record["marker"]}] for entry in users) == 1
        assert any(entry.get("id") == original[0]["Witness"]["EntryID"] for entry in users)
        worker_pid = mapping["WorkerPID"]
        unit = "workspace-pi-session@" + runtime_record["Runtime"]["InstanceID"] + ".service"
        supervisor_pid = machine.succeed("systemctl show " + unit + " -p MainPID --value").strip()
        assert int(supervisor_pid) > 0 and worker_pid > 0
        assert user("cat /proc/" + str(worker_pid) + "/cgroup") == user("cat /proc/" + supervisor_pid + "/cgroup")
        assert user("readlink /proc/" + str(worker_pid) + "/ns/mnt").strip() == user("readlink /proc/" + supervisor_pid + "/ns/mnt").strip()
        worker = load(package + "/share/dev-workspace/pi-worker.json")
        assert user("readlink -f /proc/" + str(worker_pid) + "/exe").strip() == user("readlink -f " + worker["node_executable"]).strip()
        ca_environment = dict.fromkeys(["NIX_SSL_CERT_FILE", "SSL_CERT_FILE"], "/etc/ssl/certs/ca-certificates.crt")
        ca_filter = "import json,shlex,sys; print(json.dumps({k:v for item in shlex.split(sys.stdin.read()) for k,sep,v in [item.partition('=')] if sep and k in " + repr(list(ca_environment)) + "}))"
        unit_ca = json.loads(machine.succeed("systemctl show " + shlex.quote(unit) + " -p Environment --value | python3 -c " + shlex.quote(ca_filter)))
        assert unit_ca == ca_environment, unit_ca
        worker_ca_script = "import json,pathlib; pid=" + repr(worker_pid) + "; p=pathlib.Path('/proc')/str(pid); start=lambda:(p/'stat').read_text().rsplit(') ',1)[1].split()[19]; before=start(); environment={k:v for item in (p/'environ').read_bytes().decode().split(chr(0)) for k,sep,v in [item.partition('=')] if sep and k in " + repr(list(ca_environment)) + "}; executable=str((p/'exe').resolve(strict=True)); after=start(); assert before==after; print(json.dumps(dict(pid=pid,start=before,environment=environment,executable=executable)))"
        worker_ca = json.loads(user("python3 -c " + shlex.quote(worker_ca_script)))
        assert worker_ca["pid"] == worker_pid and worker_ca["start"] == mapping["WorkerStart"], worker_ca
        assert worker_ca["environment"] == ca_environment, worker_ca
        assert worker_ca["executable"] == user("readlink -f " + worker["node_executable"]).strip(), worker_ca
        tls_proof = load("/tmp/creation-evidence/pi-tls-trust.json")
        assert tls_proof["bundle"] == ca_environment["SSL_CERT_FILE"] and tls_proof["nodeExecutable"] == worker_ca["executable"], tls_proof
        immutable = {path: user("sha256sum " + shlex.quote(path)).split()[0] for path in [prep_path, receipt_path, journal_path, completion_path, runtime_path, binding_path]}
        result = {"files": immutable, "original": original[0], "nativeId": native, "start": start, "literalRoleSHA256": hashlib.sha256(literal.encode()).hexdigest(), "worker": worker, "supervisorPID": supervisor_pid, "workerPID": worker_pid}
        result.update({"tls": tls_proof, "unitCAEnvironment": unit_ca, "workerCAIdentity": worker_ca})
        user("printf %s " + shlex.quote(json.dumps(result)) + " > /tmp/creation-evidence/pi-" + name + ".json")
        return result

    with subtest("install shipped portal, stock Codex and private external providers"):
        user("mkdir -p ~/.local/state/dev-workspaces/codex-homes/fixture " + state + " " + root + "/repos " + root + "/work " + root + "/worktrees ~/origins /tmp/creation-evidence")
        user("printf fixture-private-token > ~/.local/state/dev-workspaces/codex-homes/fixture/fixture.token && chmod 0600 ~/.local/state/dev-workspaces/codex-homes/fixture/fixture.token")
        # Alternate exists only in the host catalog. Naming must import that
        # definition rather than relying on this global primary configuration.
        config = 'model_provider="primary"\nmodel="gpt-5.5"\nmodel_reasoning_effort="xhigh"\napproval_policy="never"\n[model_providers.primary]\nname="Primary fixture"\nbase_url="http://127.0.0.1:2455/primary/v1"\nwire_api="responses"\nrequires_openai_auth=false\nsupports_websockets=false\nstream_max_retries=2\nrequest_max_retries=0\n[model_providers.alternate]\nname="Alternate fixture"\nstream_max_retries=0\nrequest_max_retries=0\n'
        user("printf %s " + shlex.quote(config) + " > ~/.local/state/dev-workspaces/codex-homes/fixture/config.toml")
        user("systemd-run --user --unit=creation-model ${python}/bin/python ${../../test/creation_model.py}")
        machine.wait_until_succeeds("curl -fsS http://127.0.0.1:2455/primary/v1/models")
        user("git config --global user.name 'Creation fixture' && git config --global user.email fixture@example.invalid")
        user("git config --global url.file:///home/developer/origins/.insteadOf git@github.com:fixture/")
        user("git init --bare --initial-branch=master ~/origins/workspace.git")
        user("git init --initial-branch=master " + root + " && cd " + root
            + " && printf '/worktrees/\\n' > .gitignore && git add .gitignore && git commit -m 'fixture: workspace' "
            + "&& git remote add origin git@github.com:fixture/workspace.git && git push origin master")
        user("nix-env --profile " + state + "/profile --set " + package)
        # Reproduce an old systemctl-created instance alias whose package was
        # collected. Ordinary registration must repair it before creation starts.
        unit_dir = "/home/developer/.config/systemd/user"
        provider_unit = "workspace-codex-provider@fixture.service"
        stale_template = "/nix/store/00000000000000000000000000000000-dev-workspace-0.2.0/share/systemd/user/workspace-codex-provider@.service"
        user("mkdir -p " + unit_dir + "/default.target.wants && ln -s " + stale_template + " " + unit_dir + "/" + provider_unit
            + " && ln -s " + stale_template + " " + unit_dir + "/default.target.wants/" + provider_unit)
        # Explicit ordinary service configuration, before its first Manager.
        user("mkdir -m 0700 -p " + state + "/pi-auth " + state + "/pi-runtime-host " + unit_dir + "/workspace-portal@fixture.service.d")
        user("printf %s " + shlex.quote(json.dumps({"openai": {"type": "api_key", "key": "synthetic-vm-only-key"}})) + " > " + state + "/pi-auth/auth.json && chmod 0600 " + state + "/pi-auth/auth.json")
        pi_environment = "[Service]\nEnvironment=DEV_WORKSPACES_PI_AUTH_DIR=" + state + "/pi-auth\nEnvironment=DEV_WORKSPACES_PI_HOST_STATE_ROOT=" + state + "/pi-runtime-host\nEnvironment=NIX_SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt\nEnvironment=SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt\n"
        user("printf %s " + shlex.quote(pi_environment) + " > " + unit_dir + "/workspace-portal@fixture.service.d/pi.conf && systemctl --user daemon-reload")
        user(package + "/bin/workspace-host register fixture " + root + " --hostname fixture.workspace.example.test")
        assert user("systemctl --user show " + provider_unit + " -p LoadState --value").strip() == "loaded"
        user("systemctl --user is-enabled " + provider_unit)
        user("systemctl --user start " + provider_unit)
        user("systemctl --user is-active " + provider_unit)
        assert user("readlink -f " + unit_dir + "/" + provider_unit).strip() == package + "/share/systemd/user/workspace-codex-provider@.service"
        for service in ["workspace-codex@fixture", "workspace-portal@fixture", "workspace-tmux@fixture", "workspace-router"]:
            machine.wait_until_succeeds(user_prefix + "systemctl --user is-active " + service)

    completed_creations = []
    try:
        with subtest("explicit default provider Solo creation and follow-up"):
            browser("create", "explicit", provider="primary", attachment=extended)
            proof("explicit", "primary")
            completed_creations.append("codex")
            if extended:
                record = checkpoint("explicit")
                initial = [entry for entry in record["transcript"]["entries"] if record["marker"] in entry.get("text", "")]
                assert any("creation-evidence.txt" in json.dumps(entry) for entry in initial), initial
                initial_native = [item for turn in native(record["threadId"])["thread"]["turns"] for item in turn["items"]
                    if item.get("type") == "userMessage" and record["marker"] in json.dumps(item)]
                assert len(initial_native) == 1, initial_native
                text = "\n".join(part["text"] for part in initial_native[0]["content"] if part["type"] == "text")
                attachments = json.loads(text.split("Attached local files (inputs; keep these files outside version control):\n", 1)[1])
                assert len(attachments) == 1 and attachments[0]["name"] == "creation-evidence.txt", attachments
                assert attachments[0]["path"].startswith(portal_state + "/uploads/files/"), attachments
                assert user("cat " + shlex.quote(attachments[0]["path"])) == "CREATION_ATTACHMENT_CONTENT"

        if extended:
            with subtest("native ascending managed input proof survives active tail and portal process restart"):
                record = checkpoint("explicit")
                before = native(record["threadId"])["thread"]
                prior_turns = {turn["id"] for turn in before["turns"]}
                assert prior_turns, before
                expected = []
                permits = []
                user("rm -f /tmp/creation-model/turn-entered /tmp/creation-items-proof.json && touch /tmp/creation-model/hold-turn")
                try:
                    turn = None
                    for index in range(2):
                        identity = str(uuid.uuid4())
                        text = "CREATION_MANAGED_PREFIX_" + str(index) + "_" + identity
                        receipt = managed_input(record, text, identity)
                        assert receipt["clientUserMessageId"] == identity, receipt
                        if turn is None:
                            turn = receipt["turnId"]
                            assert turn not in prior_turns and not receipt.get("steered", False), receipt
                            marker = text
                            held = held_model_request(marker, text)
                        else:
                            assert receipt["turnId"] == turn and receipt["steered"], receipt
                            held = advance_model_response(held, marker, text, permits)
                        expected.append({"clientId": identity, "text": text})
                    first = prefix_proof(record, turn, expected)
                    identity = str(uuid.uuid4())
                    text = "CREATION_MANAGED_PREFIX_2_" + identity
                    receipt = managed_input(record, text, identity)
                    assert receipt["turnId"] == turn and receipt["clientUserMessageId"] == identity and receipt["steered"], receipt
                    expected.append({"clientId": identity, "text": text})
                    held = advance_model_response(held, marker, text, permits)
                    tail = prefix_proof(record, turn, expected)
                    assert tail["count"] == first["count"] + 1, tail
                    old_pid = user("systemctl --user show workspace-portal@fixture.service -p MainPID --value").strip()
                    restart()
                    new_pid = user("systemctl --user show workspace-portal@fixture.service -p MainPID --value").strip()
                    assert new_pid != old_pid and int(new_pid) > 0, (old_pid, new_pid)
                    identity = str(uuid.uuid4())
                    text = "CREATION_MANAGED_PREFIX_3_" + identity
                    receipt = managed_input(record, text, identity)
                    assert receipt["turnId"] == turn and receipt["clientUserMessageId"] == identity and receipt["steered"], receipt
                    expected.append({"clientId": identity, "text": text})
                    held = advance_model_response(held, marker, text, permits)
                    recovered = prefix_proof(record, turn, expected)
                    assert recovered["count"] == 4 and recovered["users"][:3] == tail["users"], recovered
                    print(json.dumps({"nativeInputPrefix": recovered, "oldPortalPID": old_pid, "newPortalPID": new_pid}))
                finally:
                    user("${python}/bin/python -c " + shlex.quote("from pathlib import Path; "
                        + "[Path(path).unlink(missing_ok=True) for path in "
                        + repr(["/tmp/creation-model/hold-turn", *permits]) + "]"))
                # Poll the native state afresh, rather than a captured JSON string.
                machine.wait_until_succeeds(user_prefix + "sh -c " + shlex.quote(
                    "${python}/bin/python ${../../test/creation_transport.py} read " + runtime + "/app-server.sock "
                    + shlex.quote(record["threadId"]) + " | ${python}/bin/python -c " + shlex.quote(
                        "import sys,json; t=json.load(sys.stdin)['thread']; assert next(v for v in t['turns'] if v['id']==" + repr(turn) + ")['status']=='completed'")))
                after = native(record["threadId"])["thread"]
                assert after["model"] == before["model"] == "gpt-5.5", after
                assert after["reasoningEffort"] == before["reasoningEffort"] == "high", after
                assert {item["id"] for item in after["turns"]} == prior_turns | {turn}, after
                users = [item for value in after["turns"] if value["id"] == turn for item in value["items"] if item["type"] == "userMessage"]
                assert [item["clientId"] for item in users] == [item["clientId"] for item in expected], users

            with subtest("automatic naming, inherited default provider, sensitive retained team and notifications off"):
                browser("create", "automatic", auto=True, team="development", sensitive=True, notifications=False)
                proof("automatic", "primary", members=2, sensitive=True)
                naming_proof("automatic", "primary")
                assert checkpoint("automatic")["slug"].endswith("accepted-session")

            with subtest("alternate provider, fork and approved-plan destinations preserve source"):
                browser("create", "alternate", provider="alternate")
                proof("alternate", "alternate")
                browser("fork", "explicit", provider="alternate")
                browser("plan", "explicit", provider="alternate", team="development")
                proof("explicit", "primary")
                proof("explicit-fork", "alternate")
                proof("explicit-plan", "alternate", members=2)
                for kind in ["fork", "plan"]:
                    record = checkpoint("explicit-" + kind)
                    assert native(record["threadId"])["thread"]["modelProvider"] == "alternate", record

            with subtest("frozen fork settings can be restored while its terminal is subscribed"):
                browser("change-effort", "explicit-fork")
                record = checkpoint("explicit-fork")
                assert native(record["threadId"])["thread"]["reasoningEffort"] == "xhigh"
                slug = record["slug"]
                args = [package + "/bin/workspace-portal", "thread", "ensure-settings", "--require-runtime",
                    "--thread-id", record["threadId"], "--socket", runtime + "/app-server.sock",
                    "--user-state-root", state, "--workspace", root, "--session-slug", slug,
                    "--cwd", root + "/work/" + slug, "--worktrees-dir", root + "/worktrees/" + slug,
                    "--portal-base-url", "https://fixture.workspace.example.test",
                    "--portal-url", "https://fixture.workspace.example.test/" + slug + "/",
                    "--authority-dir", runtime + "/authority", "--tmux-socket", runtime + "/tmux.sock",
                    "--codex-command", state + "/codex/current/bin/codex", "--codex-version", "0.165.0",
                    "--portal-command", package + "/bin/workspace-portal", "--model", "gpt-5.5", "--effort", "high"]
                wrong = args.copy()
                wrong[wrong.index("--cwd") + 1] += "-foreign"
                machine.fail(user_prefix + "sh -c " + shlex.quote(shlex.join(wrong)))
                assert native(record["threadId"])["thread"]["reasoningEffort"] == "xhigh"
                restored = json.loads(user(shlex.join(args)))
                assert restored == {"model": "gpt-5.5", "reasoningEffort": "high"}, restored
                proof("explicit-fork", "alternate")

            with subtest("native naming retry reaches success without manual choice"):
                user("printf 2 > /tmp/creation-model/naming-overloads")
                user("touch /tmp/creation-model/naming-retry-advice")
                browser("create", "naming-native-retry", auto=True, provider="primary")
                proof("naming-native-retry", "primary")
                naming_proof("naming-native-retry", "primary", attempts=3)
                assert checkpoint("naming-native-retry")["preparationAttempt"] == 1
                user("rm /tmp/creation-model/naming-overloads")
                user("rm /tmp/creation-model/naming-retry-advice")

            with subtest("settled terminal transient naming error permits one fresh call"):
                user("printf 1 > /tmp/creation-model/naming-overloads")
                browser("create", "naming-fresh-retry", auto=True, provider="alternate")
                proof("naming-fresh-retry", "alternate")
                naming_proof("naming-fresh-retry", "alternate", attempts=2)
                assert checkpoint("naming-fresh-retry")["preparationAttempt"] == 1
                user("rm /tmp/creation-model/naming-overloads")

            with subtest("persistent transient naming error stops after two utility calls"):
                user("printf 100 > /tmp/creation-model/naming-overloads")
                browser("admit", "naming-persistent", auto=True, provider="alternate")
                browser("failed", "naming-persistent")
                stopped = status("naming-persistent")
                assert stopped["canSetName"] and not stopped.get("slug"), stopped
                naming_proof("naming-persistent", "alternate", attempts=2)
                assert user("cat /tmp/creation-model/naming-overloads").strip() == "98"
                browser("name", "naming-persistent", customName="provider-recovery")
                proof("naming-persistent", "alternate")
                user("rm /tmp/creation-model/naming-overloads")

            with subtest("failed naming stops before reservation and keeps manual recovery"):
                user("touch /tmp/creation-model/bad-name")
                browser("admit", "naming-error", auto=True, provider="alternate", attachment=True)
                browser("failed", "naming-error")
                stopped = status("naming-error")
                assert stopped["canSetName"] and not stopped.get("slug"), stopped
                assert not stopped.get("canonicalUrl"), stopped
                mapping = json.loads(user("cat " + portal_state + "/session-preparations/"
                    + checkpoint("naming-error")["requestId"] + ".json"))
                assert not mapping.get("base") and not mapping.get("slug") and not mapping.get("handoff"), mapping
                browser("name", "naming-error", customName="php-upload-progress-mitigation")
                proof("naming-error", "alternate")
                naming_proof("naming-error", "alternate")
                first = checkpoint("naming-error")
                assert first["slug"].endswith("-php-upload-progress-mitigation"), first
                initial = [entry for entry in first["transcript"]["entries"] if first["marker"] in entry.get("text", "")]
                assert any("creation-evidence.txt" in json.dumps(entry) for entry in initial), initial
                user("rm /tmp/creation-model/bad-name")

            # Transport faults forward only real native responses. The application
            # binaries, protocol and ordinary service endpoints remain unchanged.
            socket = runtime + "/app-server.sock"
            source_native = package_native_identity(package)
            source_permission = recovery_proof(checkpoint("explicit"))
            assert source_permission["status"]["held"] is False, source_permission
            source_epoch = source_permission["record"]["socket_identity"]
            assert checkpoint("explicit")["threadId"] in source_permission["record"]["active_threads"], source_permission
            source_listener = user("readlink -f " + socket).strip()
            source_service = unit_state(native_unit)
            user("printf %s " + shlex.quote(json.dumps({"permission": source_permission, "native": source_native,
                "listener": source_listener, "service": source_service})) + " > /tmp/creation-evidence/proxy-source.json")
            proxy_roots = {}
            user("mv " + socket + " " + socket + ".native")
            user("systemd-run --user --unit=creation-transport ${python}/bin/python ${../../test/creation_transport.py} proxy "
                + socket + " " + socket + ".native")
            machine.wait_until_succeeds(user_prefix + "test -S " + socket)

            with subtest("reload, interruption and retry before native creation preserve admitted settings"):
                user("touch /tmp/creation-model/hold-root-request")
                browser("admit", "before", provider="alternate", team="development")
                machine.wait_until_succeeds("test -e /tmp/creation-model/root-entered")
                restart()
                user("rm /tmp/creation-model/hold-root-request")
                browser("retry", "before")
                proxy_roots["before"] = {"identity": proof("before", "alternate", members=2),
                    "client": managed_client_state(checkpoint("before"), source_native["executable"])}

            with subtest("lost accepted initial-send reply and portal restart do not repeat the user turn"):
                user("rm -f /tmp/creation-model/send-accepted")
                user("touch /tmp/creation-model/hold-send-reply /tmp/creation-model/hold-turn")
                browser("admit", "after", provider="alternate", team="development")
                machine.wait_until_succeeds("test -e /tmp/creation-model/send-accepted")
                accepted = json.loads(user("cat /tmp/creation-model/send-accepted"))
                accepted_native = native(accepted["threadId"])["thread"]
                assert accepted_native["cwd"] == root + "/work/" + status("after")["slug"], accepted_native
                assert any(turn["id"] == accepted["turnId"] and any(item.get("type") == "userMessage" and
                    "CREATION_INITIAL_after" in json.dumps(item) for item in turn["items"])
                    for turn in accepted_native["turns"]), accepted_native
                restart()
                user("rm /tmp/creation-model/hold-send-reply /tmp/creation-model/hold-turn")
                browser("retry", "after")
                proxy_roots["after"] = {"identity": proof("after", "alternate", members=2),
                    "client": managed_client_state(checkpoint("after"), source_native["executable"])}
                for name, retained in proxy_roots.items():
                    retained["proxyPermission"] = recovery_proof(checkpoint(name))
                    assert retained["proxyPermission"]["status"]["held"] is False, retained["proxyPermission"]
                    assert checkpoint(name)["threadId"] in retained["proxyPermission"]["record"]["active_threads"], retained["proxyPermission"]
                    assert retained["proxyPermission"]["record"]["socket_identity"] != source_epoch, retained["proxyPermission"]
                    user("printf %s " + shlex.quote(json.dumps(retained))
                        + " > /tmp/creation-evidence/" + name + "/proxy-permission-client.json")
                user("systemctl --user stop creation-transport && rm -f " + socket + " && mv " + socket + ".native " + socket)

            with subtest("proxy-created roots regain source permission and actual managed clients"):
                # The proxy was a different permission epoch. Ordinary start publishes
                # root permission after its first reconcile; one sync then ensures the client.
                assert user("readlink -f " + profile).strip() == package
                assert user("readlink -f " + socket).strip() == source_listener
                current_service = unit_state(native_unit)
                assert current_service["ActiveState"] == "active" and current_service["ControlPID"] == "0", current_service
                assert all(current_service[key] == source_service[key] for key in ("MainPID", "InvocationID")), current_service
                assert user("readlink /proc/" + current_service["MainPID"] + "/exe").strip() == source_native["executable"]
                anchored = recovery_proof(checkpoint("explicit"))
                assert anchored["status"]["held"] is False and anchored["record"]["socket_identity"] == source_epoch, anchored
                for name, retained in proxy_roots.items():
                    record = checkpoint(name)
                    before = recovery_proof(record)
                    assert before["record"]["socket_identity"] in (
                        retained["proxyPermission"]["record"]["socket_identity"], source_epoch), before
                    user("printf %s " + shlex.quote(json.dumps(before))
                        + " > /tmp/creation-evidence/" + name + "/restored-listener-permission.json")
                    started = json.loads(session_source(package, record["slug"], start=True))
                    assert started["slug"] == record["slug"] and started["threadId"] == record["threadId"], started
                    session_source(package, record["slug"])
                    permission = recovery_proof(record)
                    assert permission["status"]["held"] is False and permission["record"]["socket_identity"] == source_epoch, permission
                    assert record["threadId"] in permission["record"]["active_threads"], permission
                    identity = proof(name, "alternate", members=2, evidence_name=name + "-source-restored")
                    assert identity == retained["identity"], (name, retained["identity"], identity)
                    client = managed_client_state(record, source_native["executable"])
                    assert client["session"] == retained["client"]["session"], (name, client)
                    assert all(client["pane"][key] == retained["client"]["pane"][key] for key in ("session", "id", "pid")), (name, client)
                    retained["sourceClient"] = client
                    user("printf %s " + shlex.quote(json.dumps({"permission": permission, "client": client, "start": started}))
                        + " > /tmp/creation-evidence/" + name + "-source-restored/permission-client.json")

            with subtest("ordinary deletion fences the stale creation request"):
                record = checkpoint("alternate")
                browser("delete-stale", "alternate")
                user("test ! -e " + root + "/work/" + record["slug"])
            with subtest("public maintenance bootstrap uses a packaged native identity change"):
                # Enable the ordinary native goal API only for these added cases.
                user("printf '\n[features]\ngoals=true\n' >> ~/.local/state/dev-workspaces/codex-homes/fixture/config.toml")
                policy = json.loads(user("cat " + package + "/share/dev-workspace/machine-identity-policy.json"))
                catalog = json.loads(user("cat " + package + "/share/dev-workspace/coordination.json"))
                assert policy["profileTarget"] is None and catalog.get("profileMachine") is None, (policy, catalog)
                original_marker = json.loads(user("cat " + runtime + "/registration.json"))
                source_native = package_native_identity(package)
                assert original_marker["launch"]["required_native_child_threads"] == 0, original_marker
                assert original_marker["launch"]["codex_path"] == source_native["launcher"], original_marker
                # Ordinary same-package enable creates its own startup authority.
                # The fixture fault is only timer restoration, after native-ready
                # evidence; no synthetic startup ID/grant or new native is staged.
                before_enable = unit_state(native_unit)
                before_marker = user("cat " + runtime + "/registration.json")
                startup_path = state + "/maintenance/startup.json"
                timer = "workspace-tracking-sync@fixture.timer"
                user("systemctl --user mask --force " + timer)
                enable_argv = [profile + "/bin/workspace-host", "switch", "--source", package, "--enable-maintenance"]
                enable_status, enable_output = machine.execute(user_prefix + shlex.join(enable_argv) + " 2>&1")
                assert enable_status == 1 and "command failed: systemctl --user enable --now " + timer in enable_output, (enable_status, enable_output)
                startup = json.loads(user("cat " + startup_path))
                startup_id = startup["operationId"]
                public_startup = json.loads(host(["maintenance", "startup-status", startup_id]))
                assert public_startup["startup"] == startup and public_startup["status"] == "pending", public_startup
                assert startup["schema"] == 1 and startup["pending"] and not startup["enabled"] and startup["targetEnabled"], startup
                assert startup["candidatePackage"] == package and startup["sourceProfileToken"] == startup["authorizedProfileToken"], startup
                assert len(startup["launchGrants"]) == 1, startup
                grant = startup["launchGrants"][0]
                assert grant["sequence"] == 1 and grant["invocation"] == before_enable["InvocationID"], grant
                assert len(grant["attempts"]) == 1 and grant["attempts"][0]["disposition"] == "ready", grant
                assert grant["attempts"][0]["pid"] == int(before_enable["MainPID"]), grant
                user("test ! -e " + state + "/maintenance/" + startup_id)
                assert maintenance_status() is None, "same-package enable fabricated a full operation"
                assert user("readlink -f " + profile).strip() == package
                assert unit_state(native_unit)["InvocationID"] == before_enable["InvocationID"]
                assert unit_state(native_unit)["MainPID"] == before_enable["MainPID"]
                assert user("cat " + runtime + "/registration.json") == before_marker
                user("systemctl --user unmask " + timer + " && systemctl --user daemon-reload")
                recovery_argv = ["maintenance", "recover-startup", startup_id, "--source", package]
                recovered = json.loads(host(recovery_argv))
                assert recovered["status"] == "enabled" and recovered["startup"]["enabled"] and not recovered["startup"]["pending"], recovered
                assert recovered["startup"]["launchGrants"] == startup["launchGrants"], recovered
                user("test ! -e " + state + "/codex/pending && test ! -e " + state + "/maintenance/" + startup_id)
                for family in ("auto-archive", "tracking-sync"):
                    user("systemctl --user is-enabled workspace-" + family + "@fixture.timer")
                    user("systemctl --user is-active workspace-" + family + "@fixture.timer")
                assert json.loads(host(recovery_argv)) == recovered, "completed startup recovery replay changed evidence"
                host(["switch", "--source", package, "--enable-maintenance"])
                assert json.loads(host(["maintenance", "startup-status", startup_id])) == recovered
                assert unit_state(native_unit)["InvocationID"] == before_enable["InvocationID"]
                assert unit_state(native_unit)["MainPID"] == before_enable["MainPID"]
                assert user("cat " + runtime + "/registration.json") == before_marker
                print("same-package startup recovery", json.dumps({"operationId": startup_id,
                    "initialFailure": enable_output, "startup": recovered, "nativeBefore": before_enable,
                    "nativeAfter": unit_state(native_unit)}))
                # A second registered service has independently initialized
                # settings/home. Register it before introducing a stale worktree:
                # registration restores clients through ordinary repository sync.
                # The maintenance worker must resolve each service home.
                second_root = "/home/developer/second-workspace"
                second_home = state + "/codex-homes/second"
                user("mkdir -p " + second_root + "/repos " + second_root + "/work " + second_root
                    + "/worktrees " + second_home + " && git init --initial-branch=master " + second_root)
                user("printf %s " + shlex.quote(config + "\n# Independent second workspace settings\n")
                    + " > " + second_home + "/config.toml")
                second_settings = user("cat " + second_home + "/config.toml")
                host(["register", "second", second_root, "--hostname", "second.workspace.example.test"])
                second_unit = "workspace-codex@second.service"
                machine.wait_until_succeeds(user_prefix + "systemctl --user is-active " + second_unit)
                second_before = unit_state(second_unit)
                user("test ! -e " + state + "/codex/pending")
                # A separate idle terminal takes a real provider child before
                # maintenance; its manifest must retain the original root.
                browser("create", "maintenance-bound", provider="primary")
                bound_record = checkpoint("maintenance-bound")
                session_source(profile, bound_record["slug"])
                provider_operation = str(uuid.uuid4())
                host(["provider", "request", "fixture", "alternate", provider_operation,
                    "--session", bound_record["slug"]])
                provider_deadline = time.monotonic() + 60
                while True:
                    provider_status = json.loads(host(["provider", "status", "fixture"]))
                    pending = provider_status.get("operation", {})
                    assert pending.get("id") == provider_operation, provider_status
                    if pending.get("phase") == "applied":
                        break
                    assert pending.get("phase") not in ("failed", "recovery-required", "canceled"), provider_status
                    assert time.monotonic() < provider_deadline, provider_status
                    time.sleep(0.25)
                authority_path = runtime + "/authority/" + bound_record["slug"] + ".json"
                bound_authority = json.loads(user("cat " + shlex.quote(authority_path)))
                bound_current = bound_authority["codex_active_thread_id"]
                assert bound_current != bound_record["threadId"], bound_authority
                bound_manifest_path = root + "/work/" + bound_record["slug"] + "/portal.yml"
                bound_manifest = user("cat " + shlex.quote(bound_manifest_path))
                bound_history = native(bound_current)["thread"]
                bound_original_history = native(bound_record["threadId"])["thread"]
                # Add a normal registered worktree, then make its recorded branch
                # stale. Only ordinary repository sync should refuse that state.
                user("cd " + root + " && " + shlex.join([profile + "/bin/dev-session", "worktree", "add",
                    bound_record["slug"], "workspace", "--as-is", "--branch", "maintenance-recorded"]))
                bound_worktree = root + "/worktrees/" + bound_record["slug"] + "/workspace"
                user("git -C " + shlex.quote(bound_worktree) + " branch -m maintenance-stale")
                normal_sync = user_prefix + "sh -c " + shlex.quote("cd " + root + " && "
                    + shlex.join([profile + "/bin/dev-session", "sync", bound_record["slug"], "--as-is"]))
                # Ordinary sync is fail-fast while portal observations hold
                # the session lock. Wait only for that admission contention;
                # the repository mismatch must still be the final refusal.
                sync_deadline = time.monotonic() + 60
                while True:
                    refused, refusal = machine.execute(normal_sync + " 2>&1")
                    if refused != 1 or refusal.strip() != "error: another dev-session command is changing " + bound_record["slug"]:
                        break
                    assert time.monotonic() < sync_deadline, (refused, refusal)
                    time.sleep(0.25)
                assert refused == 1 and "portal repository branch does not match worktree" in refusal, (refused, refusal)
                bound_manifest = user("cat " + shlex.quote(bound_manifest_path))
                bound_git_before = user("git -C " + shlex.quote(bound_worktree) + " status --porcelain=v1 && git -C "
                    + shlex.quote(bound_worktree) + " symbolic-ref HEAD")
                bound_windows_before = user("${pkgs.tmux}/bin/tmux -S " + runtime + "/tmux.sock list-windows -t ="
                    + bound_record["slug"] + ": -F '#{window_id}:#{window_name}:#{@dev_session_window_kind}'")
                bound_settings = user("cat " + state + "/codex-homes/fixture/config.toml")
                # First select a new control plane through ordinary native-
                # preserving admission. That selection does not own an operation.
                control_before = unit_state(native_unit)
                marker_before = user("cat " + runtime + "/registration.json")
                host(["switch", "--source", maintenance_packages["control"]])
                assert user("readlink -f " + profile).strip() == maintenance_packages["control"]
                assert unit_state(native_unit)["InvocationID"] == control_before["InvocationID"]
                assert unit_state(native_unit)["MainPID"] == control_before["MainPID"]
                assert user("cat " + runtime + "/registration.json") == marker_before
                assert maintenance_status() is None
                # Additional local scan units have no native thread/client and
                # must never become restoration intents or resume participants.
                scan_script = ("import pathlib; root=pathlib.Path(" + repr(root) + ")\n"
                    + "for i in range(128):\n"
                    + " p=root/'work'/('maintenance-scan-%03d'%i);p.mkdir();\n"
                    + " (p/'plan.md').write_text('Finite local scan fixture\\n');\n"
                    + " (p/'state.md').write_text('---\\nlifecycle: active\\n---\\n');\n"
                    + " (p/'portal.yml').write_text('schema: 1\\nslug: '+p.name+'\\nrepositories: []\\nartifacts: []\\ncodex: {}\\n')\n")
                user("${python}/bin/python -c " + shlex.quote(scan_script))
                operation, command_unit, target_native = switch_start("target", "bootstrap", pause=None)
                assert operation["sourcePackage"] == maintenance_packages["control"], operation
                assert {service["workspace"] for service in operation["services"]} == {root, second_root}, operation
                completed = switch_done(operation["operationId"], command_unit)
                assert unit_state(second_unit)["InvocationID"] != second_before["InvocationID"]
                assert user("cat " + second_home + "/config.toml") == second_settings
                assert not any(t["workspace"] == second_root for t in completed["terminalIntents"])
                bound_intents = [t for t in completed["terminalIntents"] if t["slug"] == bound_record["slug"]]
                assert len(bound_intents) == 1 and bound_intents[0]["root"] == bound_record["threadId"], completed
                assert user("cat " + shlex.quote(bound_manifest_path)) == bound_manifest
                assert json.loads(user("cat " + shlex.quote(authority_path)))["codex_active_thread_id"] == bound_current
                def retained_bound_history(metadata):
                    return {"cwd": metadata["cwd"], "turns": [turn["id"] for turn in metadata["turns"]],
                        "messages": user_texts(metadata), "modelProvider": metadata["modelProvider"],
                        "model": metadata.get("model"), "reasoningEffort": metadata.get("reasoningEffort")}
                assert retained_bound_history(native(bound_current)["thread"]) == retained_bound_history(bound_history)
                assert retained_bound_history(native(bound_record["threadId"])["thread"]) == retained_bound_history(bound_original_history)
                assert user("cat " + state + "/codex-homes/fixture/config.toml") == bound_settings
                assert user("git -C " + shlex.quote(bound_worktree) + " status --porcelain=v1 && git -C "
                    + shlex.quote(bound_worktree) + " symbolic-ref HEAD") == bound_git_before
                assert user("${pkgs.tmux}/bin/tmux -S " + runtime + "/tmux.sock list-windows -t =" + bound_record["slug"]
                    + ": -F '#{window_id}:#{window_name}:#{@dev_session_window_kind}'") == bound_windows_before
                # Observe the actual pane process, using the existing read-only
                # transport helper without its unbound-root-only assertion.
                observation = ("import json,runpy; h=runpy.run_path('${../../test/creation_transport.py}'); "
                    + "o=h['client_observation'](" + repr(runtime + "/tmux.sock") + "," + repr(bound_record["slug"])
                    + "); clients=[p for p in o['processes'] if p['executable']==" + repr(target_native["executable"])
                    + "]; assert len(clients)==1,o; assert clients[0]['argv'][-1]==" + repr(bound_current)
                    + "; print(json.dumps(o))")
                machine.wait_until_succeeds(user_prefix + "sh -c " + shlex.quote("PATH=${pkgs.tmux}/bin:$PATH ${python}/bin/python -c "
                    + shlex.quote(observation)), timeout=20)
                # Repair only the disposable stale branch after proving it never
                # blocked recorded restoration; later cases can use normal sync.
                user("git -C " + shlex.quote(bound_worktree) + " branch -m maintenance-recorded")
                assert not any(t["slug"].startswith("maintenance-scan-") for t in completed["terminalIntents"])
                assert not any(p["slug"].startswith("maintenance-scan-") for p in completed["participants"])
                user("${python}/bin/python -c " + shlex.quote("import pathlib,shutil; root=pathlib.Path(" + repr(root)
                    + "); [shutil.rmtree(root/'work'/('maintenance-scan-%03d'%i)) for i in range(128)]"))
                for name, retained in proxy_roots.items():
                    record = checkpoint(name)
                    intent = {"workspace": root, "slug": record["slug"], "root": record["threadId"],
                        "incarnation": retained["identity"]["incarnation"]}
                    assert [item for item in completed["terminalIntents"] if item["slug"] == record["slug"]] == [intent], completed
                    assert intent in completed["restoration"]["terminals"] and completed["restoration"]["completed"], completed
                    # These idle roots have terminal intents, not pause participants.
                    client = managed_client_state(record, target_native["executable"])
                    source_client = retained["sourceClient"]
                    assert client["session"] == source_client["session"], (name, client)
                    assert all(client["pane"][key] == source_client["pane"][key] for key in ("session", "id")), (name, client)
                    old = (source_client["client"]["pid"], source_client["client"]["startTime"])
                    assert all((process["pid"], process["startTime"]) != old for process in client["processes"]), (name, client)
                    identity = proof(name, "alternate", members=2, evidence_name=name + "-target-restored")
                    assert identity == retained["identity"], (name, retained["identity"], identity)
                    user("printf %s " + shlex.quote(json.dumps({"intent": intent, "client": client}))
                        + " > /tmp/creation-evidence/" + name + "-target-restored/terminal-client.json")
                current_marker = json.loads(user("cat " + runtime + "/registration.json"))
                assert current_marker["launch"]["required_native_child_threads"] == 0, current_marker
                assert current_marker["launch"]["codex_path"] == target_native["launcher"], current_marker

            with subtest("packaged cooperative pause selects profile and restores the captured team once"):
                maintenance_case("cooperative", "original", cooperative=True)

            with subtest("packaged deadline interrupts while public Stop suppresses only its member"):
                maintenance_case("deadline-stop", "target", stop=True)

            with subtest("target startup failure retains the same operation and never resumes before recovery"):
                maintenance_case("startup-failure", "original", fail=True)

        with subtest("Pi Solo public creation and original input proof"):
            # Keep the original18 Codex/maintenance campaign independent of Pi.
            assert user("readlink -f " + profile).strip() == package
            if extended:
                browser("finish", "explicit", keepPlanning=True)
            worker_metadata = json.loads(user("cat " + package + "/share/dev-workspace/pi-worker.json"))
            node = worker_metadata["node_executable"]
            tls_bundle = "/etc/ssl/certs/ca-certificates.crt"
            tls_ca_environment = dict.fromkeys(["NIX_SSL_CERT_FILE", "SSL_CERT_FILE"], tls_bundle)
            tls_proof = {"bundle": tls_bundle, "hostname": "api.openai.com", "selectedNode": node, "caEnvironment": tls_ca_environment}
            def tls_emit(stage):
                tls_proof["stage"] = stage
                summary = json.dumps(tls_proof)
                oversized = len(summary.encode()) > 16384
                if oversized:
                    summary = json.dumps({"stage": stage, "unavailable": "TLS summary exceeds 16KiB", "summaryBytes": len(summary.encode())})
                try:
                    user("printf %s " + shlex.quote(summary) + " > /tmp/creation-evidence/pi-tls-trust.json")
                finally:
                    print("PI_TLS " + stage + " " + summary, flush=True)
                if oversized:
                    raise AssertionError("TLS summary exceeds 16KiB")
            tls_certificate_script = "import hashlib,json,pathlib,ssl; p=pathlib.Path(" + repr(pi_tls) + "); root=(p/'ca.crt').read_text(); leaf=(p/'server.crt').read_text(); bundle=pathlib.Path(" + repr(tls_bundle) + ").read_bytes(); portal_path=pathlib.Path('/var/lib/dev-workspaces/tls/current/server.pem'); portal=portal_path.read_text(); print(json.dumps(dict(bundle=" + repr(tls_bundle) + ",rootDERSHA256=hashlib.sha256(ssl.PEM_cert_to_DER_cert(root)).hexdigest(),leafDERSHA256=hashlib.sha256(ssl.PEM_cert_to_DER_cert(leaf)).hexdigest(),bundleSHA256=hashlib.sha256(bundle).hexdigest(),rootPEMInBundle=root.strip() in bundle.decode(),portalLeafPath=str(portal_path),portalLeafDERSHA256=hashlib.sha256(ssl.PEM_cert_to_DER_cert(portal)).hexdigest())))"
            tls_nginx_script = (
                "import hashlib,json,pathlib,re,subprocess\n"
                "result = {\"unit\": \"nginx.service\", \"observation\": \"declared unit/config, not previously loaded bytes\"}\n"
                "try:\n"
                "    unit = subprocess.run([\"systemctl\", \"show\", \"nginx.service\", \"-p\", \"ExecStart\", \"-p\", \"MainPID\"], capture_output=True, text=True, timeout=2)\n"
                "    fields = dict(line.split(\"=\", 1) for line in unit.stdout.splitlines() if \"=\" in line)\n"
                "    command = fields.get(\"ExecStart\", \"\")\n"
                "    result.update(unitExit=unit.returncode, mainPID=fields.get(\"MainPID\"), execStart=command[:1024], execStartTruncated=len(command)>1024, unitError=unit.stderr[:256])\n"
                "    paths = sorted(set(re.findall(r\"/nix/store/[0-9a-z]{32}-nginx[.]conf\", command)))\n"
                "    if unit.returncode != 0 or len(paths) != 1:\n"
                "        result[\"unavailable\"] = \"nginx command has no unique declared config\"\n"
                "    else:\n"
                "        path = pathlib.Path(paths[0]); data = path.read_bytes(); text = data.decode()\n"
                "        result.update(configPath=str(path), configSHA256=hashlib.sha256(data).hexdigest())\n"
                "        selected = [(number, line.strip()) for number, line in enumerate(text.splitlines(), 1) if re.match(r\"^\\s*(listen|server_name|ssl_certificate|ssl_certificate_key)\\s\", line)]\n"
                "        names = [set(line[len(\"server_name \"):].rstrip(\";\").split()) for _, line in selected if line.startswith(\"server_name \")]\n"
                "        if any(name not in [{\"api.openai.com\"}, {\"*.workspace.example.test\", \"workspace.example.test\"}] for name in names):\n"
                "            result[\"unavailable\"] = \"unexpected server_name outside the two fixture vhosts\"\n"
                "        else:\n"
                "            result.update(directives=[dict(line=number, text=line[:200], truncated=len(line)>200) for number,line in selected[:16]], mappingTruncated=len(selected)>16, directiveCount=len(selected))\n"
                "except Exception as error:\n"
                "    result[\"unavailable\"] = type(error).__name__ + \": \" + str(error)[:512]\n"
                "print(json.dumps(result))\n"
            )
            try:
                tls_proof.update(json.loads(machine.succeed("python3 -c " + shlex.quote(tls_certificate_script))))
                tls_proof["nodeExecutable"] = user("readlink -f " + shlex.quote(node)).strip()
                tls_proof["nodeVersion"] = user(shlex.quote(node) + " --version").strip()
                tls_proof["nginxMapping"] = json.loads(machine.succeed("python3 -c " + shlex.quote(tls_nginx_script)))
            except Exception as metadata_error:
                tls_proof["metadataError"] = str(metadata_error)[:1024]
                try:
                    tls_emit("metadata-error")
                finally:
                    raise metadata_error
            # Evidence survives membership/handshake failure and passive export failure.
            tls_emit("before-probe")
            assert tls_proof["nodeVersion"] == "v22.23.2"
            assert tls_proof["rootPEMInBundle"], tls_proof
            trust_probe = "require('https').get('https://api.openai.com/v1/models',r=>{if(r.statusCode!==200)process.exitCode=1;const raw=r.socket.getPeerCertificate().raw;if(!r.socket.authorized||!raw||raw.length===0){process.exitCode=1;}else{console.log(require('crypto').createHash('sha256').update(raw).digest('hex'));}r.resume();}).on('error',e=>{console.error(e.message);process.exitCode=1;})"
            tls_probe_command = " ".join(key + "=" + shlex.quote(value) for key, value in tls_ca_environment.items()) + " " + shlex.quote(node) + " -e " + shlex.quote(trust_probe)
            try:
                served_leaf_sha256 = user(tls_probe_command).strip()
            except Exception as node_failure:
                try:
                    tls_proof["nodeFailure"] = str(node_failure)[:1024]
                    tls_failure_argv = [tls_openssl, "s_client", "-connect", "127.0.0.1:443", "-servername", "api.openai.com", "-showcerts", "-verify_return_error", "-verify_hostname", "api.openai.com", "-CAfile", tls_bundle]
                    tls_failure_script = (
                        "command = " + repr(tls_failure_argv) + "\n"
                        + "expected = " + repr({"api": tls_proof["leafDERSHA256"], "portal": tls_proof["portalLeafDERSHA256"]}) + "\n"
                        + "import hashlib,json,re,ssl,subprocess,time\n"
                        + "begin = time.monotonic(); stdout = \"\"; stderr = \"\"\n"
                        + "def text(value):\n"
                        + "    return value.decode(errors=\"replace\") if isinstance(value, bytes) else value or \"\"\n"
                        + "try:\n"
                        + "    process = subprocess.run(command, input=\"\", capture_output=True, text=True, timeout=5)\n"
                        + "    stdout, stderr = process.stdout, process.stderr\n"
                        + "    result = dict(exit=process.returncode, signal=-process.returncode if process.returncode<0 else None, timeout=False)\n"
                        + "except subprocess.TimeoutExpired as error:\n"
                        + "    stdout, stderr = text(error.stdout), text(error.stderr)\n"
                        + "    result = dict(exit=None, timeout=True)\n"
                        + "except Exception as error:\n"
                        + "    result = dict(unavailable=type(error).__name__ + \": \" + str(error)[:512])\n"
                        + "result.update(observation=\"subsequent strict handshake after original Node failure, not same connection\", seconds=time.monotonic()-begin, stderr=stderr[:1024], stderrTruncated=len(stderr)>1024, stdoutBytes=len(stdout.encode()), nonCertificateStdoutOmitted=True)\n"
                        + "matches = re.findall(r\"-----BEGIN CERTIFICATE-----.*?-----END CERTIFICATE-----\", stdout, re.S)\n"
                        + "certificates = []; total = 0\n"
                        + "for pem in matches:\n"
                        + "    if len(certificates)>=8 or total+len(pem.encode())>8192:\n"
                        + "        break\n"
                        + "    total += len(pem.encode()); certificate = dict(pem=pem)\n"
                        + "    try:\n"
                        + "        certificate[\"DERSHA256\"] = hashlib.sha256(ssl.PEM_cert_to_DER_cert(pem)).hexdigest()\n"
                        + "    except Exception as error:\n"
                        + "        certificate[\"parseError\"] = str(error)[:128]\n"
                        + "    certificates.append(certificate)\n"
                        + "leaf = certificates[0].get(\"DERSHA256\") if certificates else None\n"
                        + "result.update(certificates=certificates, chainTruncated=len(matches)>len(certificates), certificateUnavailable=not certificates, leafDERSHA256=leaf, candidateMatches={name:leaf==digest if leaf else None for name,digest in expected.items()})\n"
                        + "print(json.dumps(result))\n"
                    )
                    try:
                        tls_proof["subsequentStrictObservation"] = json.loads(machine.succeed("python3 -c " + shlex.quote(tls_failure_script)))
                    except Exception as capture_error:
                        tls_proof["subsequentStrictObservation"] = {"unavailable": str(capture_error)[:1024]}
                    tls_emit("probe-failure")
                except Exception as evidence_error:
                    print("PI_TLS probe-failure evidence-unavailable " + str(evidence_error)[:1024], flush=True)
                finally:
                    raise node_failure
            tls_proof.update({"servedLeafDERSHA256": served_leaf_sha256})
            tls_emit("probe-success")
            assert served_leaf_sha256 == tls_proof["leafDERSHA256"], (served_leaf_sha256, tls_proof)
            # Loopback provider only. Preserve the preceding/following Codex cases.
            machine.succeed("iptables -I OUTPUT -p tcp --dport 443 ! -d 127.0.0.0/8 -j REJECT")
            try:
                browser("pi-create", "pi-solo")
                before = pi_proof("pi-solo")
                completed_creations.append("pi")
                if extended:
                    # Exercise the installed CLI against this public Pi result,
                    # using only a disposable local repository and no native input.
                    pi_slug = checkpoint("pi-solo")["slug"]
                    pi_cli = "cd " + root + " && " + package + "/bin/dev-session "
                    assert "none" in user(pi_cli + "list " + shlex.quote(pi_slug) + " --as-is")
                    pi_repo = root + "/repos/pi-cli.git"
                    pi_worktree = root + "/worktrees/" + pi_slug + "/pi-cli"
                    user("git init --initial-branch=master /tmp/pi-cli-source && git -C /tmp/pi-cli-source commit --allow-empty -m 'fixture: Pi worktree'"
                        + " && git clone --bare /tmp/pi-cli-source " + shlex.quote(pi_repo))
                    pi_base = user("git --git-dir=" + shlex.quote(pi_repo) + " rev-parse master").strip()
                    user(pi_cli + "worktree add " + shlex.quote(pi_slug) + " pi-cli --as-is --branch pi-cli-owned --base master --no-fetch")
                    pi_manifest_path = root + "/work/" + pi_slug + "/portal.yml"
                    pi_manifest = json.loads(user("${python}/bin/python -c " + shlex.quote("import json,yaml; print(json.dumps(yaml.safe_load(open(" + repr(pi_manifest_path) + "))))")))
                    pi_registration = next(item for item in pi_manifest["repositories"] if item["name"] == "pi-cli")
                    assert pi_manifest["schema"] == 4 and pi_manifest["backend"]["kind"] == "pi" and pi_manifest["creation"]["state"] == "ready"
                    assert pi_registration["initial_base_sha"] == pi_base and pi_registration["branch"] == "pi-cli-owned"
                    user("printf '%s\\n' 'Pi CLI comparison fixture' > " + shlex.quote(pi_worktree + "/comparison.txt")
                        + " && git -C " + shlex.quote(pi_worktree) + " add comparison.txt"
                        + " && git -C " + shlex.quote(pi_worktree) + " commit -m 'fixture: advance Pi worktree'")
                    pi_head = user("git -C " + shlex.quote(pi_worktree) + " rev-parse HEAD").strip()
                    assert pi_head != pi_base
                    user("git -C " + shlex.quote(pi_worktree) + " merge-base --is-ancestor " + pi_base + " " + pi_head)
                    pi_pair = json.loads(user(pi_cli + "worktree capture-comparison " + shlex.quote(pi_slug) + " pi-cli --as-is --base " + pi_base + " --head " + pi_head))
                    assert pi_pair["base"] == pi_base and pi_pair["head"] == pi_head, pi_pair
                    user(pi_cli + "worktree remove " + shlex.quote(pi_slug) + " pi-cli --as-is")
                    user("test ! -e " + shlex.quote(pi_worktree) + " && git --git-dir=" + shlex.quote(pi_repo) + " show-ref --verify refs/heads/pi-cli-owned")
                    assert user("git --git-dir=" + shlex.quote(pi_repo) + " rev-parse refs/heads/pi-cli-owned").strip() == pi_head
                    pi_removed_manifest = json.loads(user("${python}/bin/python -c " + shlex.quote("import json,yaml; print(json.dumps(yaml.safe_load(open(" + repr(pi_manifest_path) + "))))")))
                    pi_removed_registration = next(item for item in pi_removed_manifest["repositories"] if item["name"] == "pi-cli")
                    assert pi_removed_registration["final_head_sha"] == pi_head and pi_removed_registration["initial_base_sha"] == pi_base
                    assert {k: v for k, v in pi_removed_manifest.items() if k != "repositories"} == {k: v for k, v in pi_manifest.items() if k != "repositories"}
                    pi_after_cli = pi_proof("pi-solo")
                    assert before["files"] == pi_after_cli["files"] and before["original"] == pi_after_cli["original"] and before["nativeId"] == pi_after_cli["nativeId"] and before["start"] == pi_after_cli["start"]
                    assert before["workerPID"] == pi_after_cli["workerPID"] and before["supervisorPID"] == pi_after_cli["supervisorPID"]
                    portal_pid = user("systemctl --user show workspace-portal@fixture -p MainPID --value").strip()
                    restart()
                    assert user("systemctl --user show workspace-portal@fixture -p MainPID --value").strip() != portal_pid
                    browser("pi-reconnect", "pi-solo")
                    after = pi_proof("pi-solo")
                    assert before["files"] == after["files"] and before["original"] == after["original"] and before["nativeId"] == after["nativeId"] and before["start"] == after["start"]
                evidence_script = "import gzip,base64,json; rows=[json.loads(x) for x in open('/tmp/creation-model/requests.jsonl')]; bodies=[json.loads(gzip.decompress(base64.b64decode(x['body']))) for x in rows if x['provider']=='pi']; assert bodies; literal=" + repr("CREATION_LEAD_INSTRUCTIONS: return the fixture reply; do not run tools.") + "; assert any(literal in json.dumps(b,ensure_ascii=False) or literal in b.get('instructions',str()) for b in bodies); print(len(bodies))"
                user("${python}/bin/python -c " + shlex.quote(evidence_script))
            finally:
                machine.succeed("iptables -D OUTPUT -p tcp --dport 443 ! -d 127.0.0.0/8 -j REJECT")
            # Ordinary Codex remains writable after the Pi interval.
            if extended:
                browser("finish", "explicit")

        assert completed_creations == ["codex", "pi"], completed_creations
        print(json.dumps({"creationSuite": "extended" if extended else "smoke", "completedBackends": completed_creations}))

    except Exception:
        try:
            # Later failure-only allocation sample, before exports write more files.
            storage_sample = {"sampledAtUnix": time.time(), "stage": "after-failure-before-exports"}
            storage_paths = ["/tmp/creation-model", "/tmp/creation-evidence",
                "/home/developer/.local/state/dev-workspaces/codex-homes/fixture", portal_state, "/var/log"]
            storage_script = ("${pkgs.coreutils}/bin/df -P -B1 -- \"$@\"; storage_blocks=$?; "
                "${pkgs.coreutils}/bin/df -P -i -- \"$@\"; storage_inodes=$?; "
                "${pkgs.coreutils}/bin/du -s -B1 -- \"$@\"; storage_allocated=$?; "
                "printf 'dfBlocksStatus=%s dfInodesStatus=%s duAllocatedStatus=%s\\n' \"$storage_blocks\" \"$storage_inodes\" \"$storage_allocated\"; "
                "test \"$storage_blocks:$storage_inodes:$storage_allocated\" = 0:0:0")
            storage_status, storage_output = machine.execute(shlex.join(["${pkgs.coreutils}/bin/timeout", "10",
                "sh", "-c", storage_script, "failure-storage"] + storage_paths) + " 2>&1", timeout=10)
            storage_sample.update(status=storage_status, available=storage_status == 0, output=storage_output)
            print(json.dumps({"failureStorageSample": storage_sample}))
        except Exception as storage_error:
            try:
                print(json.dumps({"failureStorageSample": {"sampledAtUnix": time.time(),
                    "stage": "after-failure-before-exports", "available": False, "error": type(storage_error).__name__}}))
            except Exception:
                pass
        try:
            import textwrap
            timing_export = textwrap.dedent("""
                import datetime, json, os, pathlib
                root = pathlib.Path('/tmp/creation-evidence')
                limit = 1024 * 1024
                metadata = {'capturedAt': datetime.datetime.now(datetime.timezone.utc).isoformat(),
                            'limitBytes': limit, 'originalBytes': None, 'exportedBytes': 0, 'truncated': None}
                try:
                    with open('/var/log/nginx/creation-timing.jsonl', 'rb') as source:
                        size = os.fstat(source.fileno()).st_size
                        metadata.update(originalBytes=size, truncated=size > limit)
                        source.seek(max(0, size - limit))
                        data = source.read(min(size, limit))
                except FileNotFoundError:
                    metadata['missing'] = True
                except OSError as error:
                    metadata['readError'] = str(error)[:500]
                else:
                    try:
                        (root / 'nginx-timing.jsonl').write_bytes(data)
                        metadata['exportedBytes'] = len(data)
                    except OSError as error:
                        metadata['exportError'] = str(error)[:500]
                (root / 'nginx-timing-metadata.json').write_text(json.dumps(metadata, indent=2))
            """)
            timing_status, timing_output = machine.execute("${python}/bin/python -c " + shlex.quote(timing_export))
            print(json.dumps({"timingExportStatus": timing_status, "output": timing_output[:1000]}))
        except Exception as timing_error:
            print(json.dumps({"timingExportError": str(timing_error)[:1000]}))
        try:
            # These reads occur after the browser failure, never as readiness proof.
            import textwrap
            passive = textwrap.dedent(r"""
                import datetime, json, pathlib, re, subprocess, sys, time, uuid
                root = pathlib.Path('/tmp/creation-evidence')
                failure = json.loads((root / 'browser-failure.json').read_text())
                record = failure.get('record') or {}
                slug, identity = record.get('slug', ""), record.get('threadId', "")
                result = {'stage': 'after-failure-passive', 'slug': slug, 'threadId': identity, 'reads': []}
                exact = (re.fullmatch(r'[0-9]{4}-[0-9]{2}-[0-9]{2}-[a-z0-9-]+', slug) and
                         record.get('canonicalUrl') == '/' + slug + '/' and
                         re.fullmatch(r'[0-9a-f-]{36}', identity) and str(uuid.UUID(identity)) == identity)
                if exact:
                    runtime, python, transport = sys.argv[1:]
                    commands = [
                        ('native', [python, transport, 'read', runtime + '/app-server.sock', identity]),
                        ('portal', ['curl', '--silent', '--show-error', '--max-time', '8', '--unix-socket',
                         runtime + '/portal.sock', '--write-out', '\n%{http_code}',
                         'http://localhost/api/sessions/' + slug + '/thread/page'])]
                    for kind, command in commands:
                        reading = {'kind': kind, 'startedAt': datetime.datetime.now(datetime.timezone.utc).isoformat()}
                        started = time.monotonic()
                        try:
                            process = subprocess.run(command, capture_output=True, text=True, timeout=8)
                            reading.update(exit=process.returncode, stdoutBytes=len(process.stdout.encode()),
                                           stderr=process.stderr[:500])
                            output = process.stdout
                            if kind == 'portal':
                                output, _, reading['httpStatus'] = output.rpartition('\n')
                            payload = json.loads(output)
                            thread = payload['thread'] if kind == 'native' else payload
                            entries = ([dict(item, turnId=turn['id'], turnStatus=turn['status'])
                                        for turn in thread.get('turns', []) for item in turn.get('items', [])]
                                       if kind == 'native' else thread.get('entries', []))
                            reading.update(parsed=True, threadId=thread.get('id' if kind == 'native' else 'threadId'),
                                           status=thread.get('status'), entryCount=len(entries),
                                           initialCount=sum(failure['name'] and 'CREATION_INITIAL_' + failure['name'] in
                                                            json.dumps(item) for item in entries
                                                            if item.get('type', item.get('kind')) == 'userMessage'),
                                           replyCount=sum(item.get('text') == 'CREATION_REPLY_' + record['provider']
                                                          for item in entries
                                                          if item.get('type', item.get('kind')) == 'agentMessage'),
                                           entries=[{key: item.get(key) for key in ('type', 'kind', 'id', 'itemId',
                                                    'turnId', 'turnStatus')} for item in entries[-24:]])
                        except subprocess.TimeoutExpired:
                            reading['timeoutSeconds'] = 8
                        except Exception as error:
                            reading.update(parsed=False, error=str(error)[:500])
                        reading.update(endedAt=datetime.datetime.now(datetime.timezone.utc).isoformat(),
                                       elapsedSeconds=time.monotonic() - started)
                        result['reads'].append(reading)
                else:
                    result['skipped'] = 'exact failed browser identity unavailable'
                (root / 'post-failure-passive.json').write_text(json.dumps(result, indent=2))
            """)
            diagnostic_status, diagnostic_output = machine.execute(user_prefix + "sh -c " + shlex.quote(
                "${python}/bin/python -c " + shlex.quote(passive) + " " + shlex.quote(runtime)
                + " ${python}/bin/python ${../../test/creation_transport.py}"))
            print(json.dumps({"postFailureDiagnosticStatus": diagnostic_status, "output": diagnostic_output[:1000]}))
            print(user("journalctl --user --no-pager -n 180 -u workspace-portal@fixture -u workspace-codex@fixture -u creation-transport"))
            print(user("systemctl --user show " + native_unit + " " + portal_unit + " " + router_unit
                + " --property=ActiveState,SubState,MainPID,ControlPID,InvocationID,Result"))
            maintenance_journal_status, maintenance_journal_output = machine.execute(user_prefix + "sh -c " + shlex.quote(
                "journalctl --user --no-pager -n 120 -u 'workspace-maintenance@*' -u 'creation-maintenance-*'"))
            print(json.dumps({"maintenanceJournalStatus": maintenance_journal_status, "output": maintenance_journal_output}))
            print(user("find /tmp -maxdepth 1 -name 'creation-*.json' -exec cat {} \\;"))
            naming_script = ("import json,pathlib,runpy; root=pathlib.Path('/tmp/creation-model'); "
                "rows=runpy.run_path('${../../test/creation_model.py}')['request_rows']; naming=[]\n"
                "for row in rows():\n"
                " if row['body'].get('model')=='gpt-6-luna': naming.append({k:row.get(k) for k in ['index','provider','overload','retryAdvice']})\n"
                "print(json.dumps({'namingResponses':naming, "
                "'overloadsRemaining':(root/'naming-overloads').read_text() if (root/'naming-overloads').exists() else None, "
                "'retryAdviceEnabled':(root/'naming-retry-advice').exists()}))")
            print(user("${python}/bin/python -c " + shlex.quote(naming_script)))
        except Exception as diagnostic_error:
            print(json.dumps({"failureDiagnosticError": str(diagnostic_error)[:1000]}))
        raise
    finally:
        machine.copy_from_vm("/tmp/creation-evidence", "creation-evidence")
        machine.copy_from_vm("/tmp/creation-model", "creation-model")
  '';
}
