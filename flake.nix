{
  description = "Reusable development workspaces backed by Codex App Server";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.11";
    llm-agents.url = "github:numtide/llm-agents.nix/92ed3c3ffc6ce4331415c5167b7f84068b9a4d46";
    pi.url = "github:earendil-works/pi/a22b888a58fe55b668cc45b80749ec88d4eb4ddc";
    # Site composition can override this input with its tested fork revision.
    snajpagent.url = "github:snajpa/snajpagent/a7c2d628845d19399bb57a7c02f04aa3ab2ee38c";
    codex-web = {
      url = "github:aither64/codex-web/025d8b237e564b4392e0844e9145ca78ee33e9f9";
      flake = false;
    };
  };

  outputs =
    inputs@{
      self,
      nixpkgs,
      llm-agents,
      pi,
      snajpagent,
      codex-web,
      ...
    }:
    let
      system = "x86_64-linux";
      pkgs = import nixpkgs { inherit system; };
      hostPaths = (import ./nix/host-paths.nix { inherit (nixpkgs) lib; }).defaults;
      mkCodexPackage = import ./nix/codex-package.nix;
      # Use the exact upstream derivation so its signed cache remains usable.
      codexNative = llm-agents.packages.${system}.codex;
      codexPackageCheck = import ./nix/tests/codex-package.nix {
        inherit mkCodexPackage pkgs;
        codex = codexNative;
      };
      piUpstream = builtins.fromJSON (builtins.readFile ./pi-runtime/upstream.json);
      mkPiSdkSource =
        platform:
        let
          sourcePkgs = import nixpkgs { system = platform; };
        in
        sourcePkgs.applyPatches {
          name = "pi-sdk-context-source";
          src = pi;
          patches = [ ./nix/patches/pi-sdk-context-no-listeners.patch ];
        };
      mkPiWorker =
        pkgs:
        assert pi.rev == piUpstream.revision;
        pkgs.callPackage ./nix/pi-worker.nix {
          src = self;
          piPackage = pi.packages.${pkgs.stdenv.hostPlatform.system}.default.override {
            source = mkPiSdkSource pkgs.stdenv.hostPlatform.system;
          };
          # Keep the SDK's tested Node, including its upstream nixpkgs lock.
          nodejs =
            (import pi.inputs.nixpkgs {
              system = pkgs.stdenv.hostPlatform.system;
            }).nodejs_22;
        };
      piWorker = mkPiWorker pkgs;
      piRuntimeManifest = pkgs.writeText "dev-workspace-pi-runtime.json" (
        builtins.toJSON {
          schema = 1;
          host_launcher_contract = 1;
          launch_request_schema = 1;
          handshake_schema = 1;
          supervisor_entrypoint = "bin/workspace-portal";
          supervisor_command = [
            "pi-runtime"
            "supervise"
          ];
        }
      );
      snajpagentNative = import ./nix/snajpagent-package.nix { inherit snajpagent system; };
      # The combined generation is pinned with both the Go and browser consumers.
      codexWebVersion = "v0.0.0-${codex-web.lastModifiedDate}-${builtins.substring 0 12 codex-web.rev}";
      qualifiedComposer = codex-web.rev == "025d8b237e564b4392e0844e9145ca78ee33e9f9";
      mkPackageWithSnajpagent =
        snajpagentPackage:
        {
          activationEnvironmentAliases ? [ ],
          pkgs,
          extensions ? { },
          routerSocket ? hostPaths.routerSocket,
          teamConfig ? null,
          coordinationConfig ? null,
          machineIdentityConfig ? null,
          integrationConfig ? null,
          piProviderConfig ? null,
          piDirectProviderConfig ? null,
          piModelConfig ? null,
          providerFallbackConfig ? null,
          portalServing ? null,
          snajpagentTerminalAttachRevision ? null,
          snajpagentCodexEnrollmentRevision ? null,
          snajpagentManagedNewRevision ? null,
          snajpagentGatewayTurnsRevision ? null,
          snajpagentManagedSessionRevision ? null,
          snajpagentNativeTeamRevision ? null,
          snajpagentNativeTeamGoalsRevision ? null,
          snajpagentNativeDirectRevision ? null,
          snajpagentRoomRecovery ? null,
          snajpagentRecoveryPriorB ? null,
          snajpagentRecoveryCompanion ? null,
          userNamespace ? "dev-workspaces",
        }:
        let
          lockedLinuxNative =
            feature: revision:
            if revision == null then
              null
            else
              assert nixpkgs.lib.assertMsg (
                pkgs.stdenv.hostPlatform.isLinux
                && builtins.isString revision
                && builtins.match "[0-9a-f]{40}" revision != null
                && revision == (snajpagent.rev or null)
              ) "snajpagent ${feature} requires the exact locked Linux native revision";
              snajpagentNative;
          attachPackage = lockedLinuxNative "terminal attach" snajpagentTerminalAttachRevision;
          nativeLocales = (import snajpagent.inputs.nixpkgs { inherit system; }).glibcLocales;
          snajpagentTerminalAttach =
            if attachPackage == null then
              null
            else
              {
                package = attachPackage;
                # Use the same locale archive as the native install check.
                glibcLocales = nativeLocales;
              };
          enrollmentPackage = lockedLinuxNative "Codex enrollment" snajpagentCodexEnrollmentRevision;
          managedNewPackage = lockedLinuxNative "managed New" snajpagentManagedNewRevision;
          gatewayTurnsPackage = lockedLinuxNative "gateway turns" snajpagentGatewayTurnsRevision;
        in
        assert nixpkgs.lib.assertMsg (
          gatewayTurnsPackage == null || qualifiedComposer
        ) "snajpagent gateway turns require the qualified codex-web composer revision";
        pkgs.callPackage (import ./nix/workspace-portal.nix {
          inherit lockedLinuxNative nativeLocales;
          verifyComposer = src: version:
            qualifiedComposer && toString src == toString codex-web && version == codexWebVersion;
          standaloneAttach = snajpagentTerminalAttach;
          standaloneEnrollment = enrollmentPackage;
          standaloneManagedNew = managedNewPackage;
          standaloneGatewayTurns = gatewayTurnsPackage;
        }) {
          src = self;
          codex = mkCodexPackage {
            inherit pkgs;
            codex = codexNative;
          };
          codexModelCatalog = "${codex-web}/codex/ephemeral_luna_models_0177.json";
          codexWebSrc = codex-web;
          inherit codexWebVersion;
          piWorker = mkPiWorker pkgs;
          inherit
            piRuntimeManifest
            snajpagentPackage
            snajpagentManagedSessionRevision
            snajpagentNativeTeamRevision
            snajpagentNativeTeamGoalsRevision
            snajpagentNativeDirectRevision
            snajpagentRoomRecovery
            snajpagentRecoveryPriorB
            snajpagentRecoveryCompanion
            ;
          inherit
            activationEnvironmentAliases
            extensions
            routerSocket
            teamConfig
            coordinationConfig
            machineIdentityConfig
            integrationConfig
            piProviderConfig
            piDirectProviderConfig
            piModelConfig
            providerFallbackConfig
            portalServing
            userNamespace
            ;
        };
      mkPackage = mkPackageWithSnajpagent null;
      runtimeContract = "${self}/portal/internal/session/runtime-contract.json";
      runtimeAuthorityCorpus = "${self}/test/fixtures/runtime-authority-corpus.json";
      devWorkspace = mkPackage { inherit pkgs; };
      checkedPackage = devWorkspace.override { doCheck = true; };
    in
    {
      lib = {
        daybreakStartingPolicySchema = 3;
        coordinationCommandLibrary = "${self}/libexec/workspace-coordination-command.rb";
        inherit
          hostPaths
          mkCodexPackage
          mkPackage
          mkPackageWithSnajpagent
          runtimeAuthorityCorpus
          runtimeContract
          ;
      };
      packages.${system} = {
        codex-native = codexNative;
        default = devWorkspace;
        dev-workspace = devWorkspace;
        workspace-host = devWorkspace;
        workspace-portal = devWorkspace;
        pi-worker = piWorker;
        pi-sdk-source = mkPiSdkSource system;
        snajpagent = snajpagentNative;
        session-creation-extended = import ./nix/tests/session-creation.nix {
          inherit pkgs self mkPackage;
          extended = true;
        };
      };
      devShells.${system}.default = pkgs.mkShell {
        inputsFrom = [ checkedPackage ];
        packages = [
          pkgs.go
          pkgs.ruby
          pkgs.git
          pkgs.nix
          pkgs.nodejs
          pkgs.jq
        ];
        GOFLAGS = "-mod=readonly";
      };
      apps.${system}.workspace-host = {
        type = "app";
        program = "${devWorkspace}/bin/workspace-host";
      };
      checks.${system} = devWorkspace.rubyChecks // {
        codex-package = codexPackageCheck;
        codex-package-fixture = codexPackageCheck.fixture;
        package = checkedPackage;
        package-check-separation = import ./nix/tests/package-check-separation.nix {
          inherit
            pkgs
            self
            mkPackage
            checkedPackage
            ;
          rubyCheckSet = pkgs.callPackage ./nix/ruby-checks.nix { src = self; };
        };
        pi-worker = import ./nix/tests/pi-worker.nix {
          inherit pkgs piWorker piRuntimeManifest;
          alternatePiWorker = mkPiWorker (import pi.inputs.nixpkgs { inherit system; });
          src = self;
        };
        pi-runtime-host-unit =
          pkgs.runCommand "dev-workspace-pi-runtime-host-unit"
            {
              nativeBuildInputs = [ pkgs.ruby ];
            }
            ''
              ruby ${self}/test/pi_runtime_host_test.rb
              touch "$out"
            '';
        pi-runtime-host = import ./nix/tests/pi-runtime-host.nix {
          inherit pkgs self;
        };
        pi-runtime-host-environment = import ./nix/tests/pi-runtime-host-environment.nix {
          inherit pkgs;
        };
        ruby-source-filter = import ./nix/tests/ruby-source-filter.nix { inherit pkgs; };
        host-module = import ./nix/tests/host-module.nix {
          inherit pkgs nixpkgs self;
        };
        host-auth-benchmark = pkgs.runCommand "dev-workspace-host-auth-benchmark" { } ''
          ${pkgs.python3}/bin/python3 ${./test/host_auth_benchmark.py} \
            --htpasswd ${pkgs.apacheHttpd}/bin/htpasswd \
            --apache-version ${nixpkgs.lib.escapeShellArg pkgs.apacheHttpd.version}
          touch "$out"
        '';
        host-module-idempotency = import ./nix/tests/host-module-idempotency.nix {
          inherit pkgs self;
        };
        session-recovery-boot = import ./nix/tests/session-recovery-boot.nix {
          inherit pkgs self devWorkspace;
        };
        session-archive-lifecycle = import ./nix/tests/session-archive-lifecycle.nix {
          inherit pkgs self devWorkspace;
        };
        session-creation = import ./nix/tests/session-creation.nix {
          inherit pkgs self mkPackage;
        };
        host-package-contract = import ./nix/tests/host-package-contract.nix {
          inherit devWorkspace hostPaths pkgs;
        };
        extension-catalog = import ./nix/tests/extension-catalog.nix {
          inherit pkgs mkPackage;
        };
        agent-team-catalog = import ./nix/tests/agent-team-catalog.nix {
          inherit pkgs mkPackage;
        };
        user-namespace = import ./nix/tests/user-namespace.nix {
          inherit pkgs mkPackage;
        };
        generic-source = pkgs.runCommand "dev-workspace-generic-source" { } ''
          first=vps
          second=aither
          forbidden="$first"'free|'"$second"'dev'
          if grep -RilE "$forbidden" ${self} --exclude-dir=.git > matches; then
            cat matches >&2
            exit 1
          fi
          if ${pkgs.findutils}/bin/find ${self} -printf '%P\n' | grep -iE "$forbidden" > matches; then
            cat matches >&2
            exit 1
          fi
          touch "$out"
        '';
      };
      nixosModules.host = import ./nix/host-module.nix;
      nixosModules.piRuntimeHost = import ./nix/pi-runtime-host.nix;
      nixosConfigurations.example = nixpkgs.lib.nixosSystem {
        inherit system;
        modules = [
          self.nixosModules.host
          ./nix/example-host.nix
        ];
      };
    };
}
