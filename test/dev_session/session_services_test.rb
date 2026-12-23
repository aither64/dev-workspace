# frozen_string_literal: true

require 'timeout'
require_relative '../support/dev_session_test_case'
require_relative '../support/pi_creation_fixture'
require_relative 'lifecycle_commands_test'
require_relative 'ordinary_readiness_test'

class DevSessionTest < Minitest::Test
  include PiCreationFixture
  # Models only explicitly launched units, with cgroup.events in disposable state.
  # Native systemd/cgroup behavior is covered by session-archive-lifecycle.
  class ServiceManagerFixture
    Status = Struct.new(:ok) do
      def success? = ok
      def exitstatus = ok ? 0 : 1
    end
    attr_reader :calls, :units, :environments
    attr_accessor :lost_reply, :unavailable, :residual, :before_launch, :stop_observer, :fast_exit

    def initialize(root)
      @root, @calls, @units, @environments = root, [], {}, []
      FileUtils.mkdir_p(root)
      File.write(File.join(root, 'cgroup.controllers'), 'cpu memory')
    end

    def with_timeout(_seconds)
      yield
    end

    def capture(argv, allow_failure: false, env: nil)
      argv = argv.drop(3) if argv.first == 'timeout'
      @calls << argv
      @environments << env.dup
      raise DevSession::CommandError.new(argv, Status.new(false), '', 'private fixture connection detail') if unavailable
      case argv.first
      when 'systemd-run'
        before_launch&.call
        name = argv.find { |arg| arg.start_with?('--unit=') }.delete_prefix('--unit=')
        description = argv.find { |arg| arg.start_with?('--description=') }.delete_prefix('--description=')
        group = "/fixture/app.slice/#{name}"
        FileUtils.mkdir_p(File.join(@root, group))
        File.write(File.join(@root, group, 'cgroup.events'), "populated 1\n")
        @units[name] = { 'Id' => name, 'LoadState' => 'loaded', 'ActiveState' => 'active', 'SubState' => 'running',
          'Description' => description, 'InvocationID' => SecureRandom.hex(16), 'ControlGroup' => group, 'Job' => '',
          'Transient' => 'yes', 'Type' => 'exec', 'Restart' => 'no', 'RemainAfterExit' => 'yes',
          'Slice' => 'app.slice',
          'KillMode' => 'control-group', 'SendSIGKILL' => 'yes', 'TimeoutStopUSec' => '15s', 'Triggers' => '', 'TriggeredBy' => '' }
        if fast_exit
          @units[name]['ControlGroup'] = ''
          @units[name]['SubState'] = 'exited'
          if fast_exit == :failed
            @units[name]['ActiveState'] = 'failed'
            @units[name]['SubState'] = 'failed'
          end
          FileUtils.rm_r(File.join(@root, group))
        end
        raise 'fixture launch response lost' if lost_reply
      when 'systemctl'
        verb = argv[2]
        unit = verb == 'show' ? argv[3] : argv.last
        case verb
        when 'show'
          return ["/fixture\n", '', Status.new(true)] if argv[3] == '--property=ControlGroup'
          values = @units[unit] || { 'LoadState' => 'not-found', 'Job' => '' }
          return [values.map { |key, value| "#{key}=#{value}\n" }.join, '', Status.new(true)]
        when 'stop'
          stop_observer&.call(unit)
          values = @units.fetch(unit)
          values['ActiveState'] = 'inactive'
          values['SubState'] = 'dead'
          group = values.fetch('ControlGroup')
          File.write(File.join(@root, group, 'cgroup.events'), "populated #{residual ? 1 : 0}\n") unless group.empty?
        when 'reset-failed'
          @units.delete(unit)
        else
          raise "unexpected fixture verb: #{verb}"
        end
      else
        raise "unexpected fixture command: #{argv.first}"
      end
      ['', '', Status.new(true)]
    end
  end

  def with_services_fixture(archive: false, pi: false, fork: false)
    with_workspace do |workspace|
      slug = '2026-06-06-managed-services'
      if pi
        runner, records, paths, authority_path = pi_ready_session_fixture(workspace, fork:)
        slug = records[:intent]['slug']
        runner.instance_variable_get(:@command_runner).define_singleton_method(:capture) do |*_args, **_options|
          raise 'Pi service admission must not call a native runtime'
        end
      else
        runner = archive ? archive_runner_for(workspace) : runner_for(workspace)
        runner.ensure_tracking_files(slug)
      end
      if archive
        commit_archive_fixture(workspace, slug, lifecycle: 'active')
        runner.instance_variable_get(:@env)['DEV_WORKSPACE_DEFER_TRACKING'] = '1'
        configure_workspace_origin(workspace)
      elsif !pi
        runner.send(:ensure_portal_manifest, slug)
      end
      root = File.join(workspace, '.test-cgroups')
      manager = ServiceManagerFixture.new(root)
      runner.define_singleton_method(:service_command_runner) { manager }
      original = runner.method(:session_services)
      elapsed = 0.0
      runner.define_singleton_method(:session_services) do |selected|
        store = original.call(selected)
        store.define_singleton_method(:cgroup_root) { root }
        # Advance fixture deadlines only during simulated polling. Filesystem
        # fsync and CI scheduling must not consume a 150 ms test deadline.
        store.define_singleton_method(:monotonic) { elapsed }
        store.define_singleton_method(:sleep) { |seconds| elapsed += seconds }
        store.define_singleton_method(:bounded) do |&block|
          previous = @deadline
          @deadline ||= monotonic + 0.15
          block.call
        ensure
          @deadline = previous
        end
        store
      end
      yield runner, manager, workspace, slug, records, paths, authority_path
    end
  end

  def launch_service(runner, workspace, slug, id: SecureRandom.uuid, label: 'preview', argv: ['/bin/server', '--token=private-fixture'])
    runner.service_action(slug, as_is: true, action: 'run', id:, label:, cwd: File.join(workspace, 'work', slug), argv:)
  end

  def with_snajpagent_services_fixture(installed_cli: false)
    with_services_fixture do |runner, manager, workspace, slug|
      authority = File.join(workspace, 'authority')
      FileUtils.mkdir_p(authority, mode: 0o700)
      runner.instance_variable_set(:@authority_dir, authority)
      runner.instance_variable_get(:@env).merge!(
        'DEV_WORKSPACE_NAME' => 'example', 'DEV_WORKSPACES_CONFIG' => File.join(workspace, 'registry.json')
      )
      runtime_lock = File.join(authority, "#{slug}.lock")
      File.write(runtime_lock, '', perm: 0o600)
      package = File.join(workspace, 'package')
      profile = File.join(workspace, 'profile')
      FileUtils.mkdir_p(package)
      File.symlink(package, profile)

      state_root = runner.instance_variable_get(:@workspace_state_root)
      bindings = WorkspaceSessionBackends.binding_directory(state_root, workspace)
      FileUtils.mkdir_p(bindings, mode: 0o700)
      binding_path = File.join(bindings, "#{slug}.json")
      incarnation = 'a' * 64
      binding = {
        'schema' => 1, 'backend' => 'snajpagent', 'backend_contract' => 1, 'workspace' => workspace, 'slug' => slug,
        'session_incarnation' => incarnation, 'creation_receipt_id' => 'b' * 64, 'revision' => 3, 'state' => 'ready',
        'conversations' => [{'address' => 'lead', 'incarnation' => 'c' * 64, 'state' => 'ready', 'native_id' => 'd' * 32}]
      }
      File.write(binding_path, JSON.generate(binding), perm: 0o600)
      manifest_path = File.join(workspace, 'work', slug, 'portal.yml')
      manifest = {
        'schema' => 8, 'slug' => slug, 'backend' => {'kind' => 'snajpagent', 'contract' => 1, 'session_incarnation' => incarnation},
        'creation' => {'state' => 'ready', 'initial_goal_sent' => true, 'goal_sha256' => 'e' * 64},
        'repositories' => [], 'artifacts' => []
      }
      File.write(manifest_path, YAML.dump(manifest))

      test = self
      proof = {calls: [], response: "ready\n"}
      runner.instance_variable_get(:@command_runner).define_singleton_method(:capture) do |argv, allow_failure:, pass_fds:|
        test.assert(allow_failure)
        proof[:calls] << argv
        test.assert_equal([File.join(package, 'bin/workspace-portal'), 'snajpagent-runtime', 'worktree', 'check'], argv.first(4))
        test.assert_equal(slug, argv.fetch(argv.index('--slug') + 1))
        test.assert_equal(%w[--transition-fd --runtime-fd].map { |flag| argv.fetch(argv.index(flag) + 1) },
                          pass_fds.map { |fd| fd.fileno.to_s })
        [File.join(authority, "#{slug}.creation.lock"), *pass_fds.map(&:path)].each do |path|
          File.open(path, File::RDONLY) { |file| test.refute(file.flock(File::LOCK_EX | File::LOCK_NB), "unheld #{path}") }
        end
        [proof[:response], '', ServiceManagerFixture::Status.new(true)]
      end

      transition_path = File.join(workspace, 'transition.lock')
      if installed_cli
        args = ['--workspace', workspace, '--authority-dir', authority, '--transition-lock', transition_path,
                '--host-profile', profile, '--expected-host-generation', package,
                '--expected-host-profile-token', DevWorkspaceProfileIdentity.token(profile)]
        invoke = lambda do |*options, status: 0|
          output, errors = StringIO.new, StringIO.new
          cli = DevSession::CLI.new([*args, 'service', *options], out: output, err: errors, env: {})
          cli.define_singleton_method(:runner) { runner }
          assert_equal(status, cli.run, errors.string)
          status.zero? ? JSON.parse(output.string) : errors.string
        end
        yield runner, manager, workspace, slug, binding_path, manifest_path, proof, invoke
        next
      end

      File.open(transition_path, File::RDWR | File::CREAT, 0o600) do |transition|
        transition.flock(File::LOCK_SH)
        invocation = DevSession::CommunicationInvocation.new(file: transition, path: transition_path, package:, profile:)
        runner.with_communication_invocation(invocation) do
          yield runner, manager, workspace, slug, binding_path, manifest_path, proof
        end
      end
    end
  end

  def services_files(runner, slug)
    runner.session_services(slug).files
  end

  def with_service_reader_wait(runner, slug, action:)
    waiting = Queue.new
    runner.define_singleton_method(:lifecycle_access_waiting) { |_slug| waiting << true }
    holder = File.open(runner.send(:session_lock_file, slug), File::RDWR | File::CREAT, 0o600)
    holder.flock(File::LOCK_SH)
    worker = Thread.new do
      action.call
    rescue StandardError => error
      error
    end
    Timeout.timeout(5) { waiting.pop }
    yield holder, worker
  ensure
    holder&.close
    if worker && !worker.join(5)
      worker.kill
      Timeout.timeout(5) { worker.join }
    end
  end

  def test_lifecycle_active_receipt_lookup_never_invents_an_owner
    with_workspace do |workspace|
      runner = runner_for(workspace)
      slug = '2026-11-25-saved-owner'
      workspace_id = "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}"
      path = File.join(runner.instance_variable_get(:@workspace_state_root), 'portal', workspace_id, 'lifecycle-operations.json')
      assert_nil runner.send(:active_lifecycle_receipt_id, slug, 'archive')
      id = 'b' * 64
      record = {'slug' => slug, 'kind' => 'archive', 'state' => 'failed', 'options' => {'journalId' => id}}
      payload = {'schema' => 2, 'workspace' => workspace, 'operations' => [record]}
      FileUtils.mkdir_p(File.dirname(path), mode: 0o700)
      File.write(path, JSON.generate(payload), mode: 'w', perm: 0o600)
      before = File.binread(path)
      assert_equal id, runner.send(:active_lifecycle_receipt_id, slug, 'archive')
      assert_raises(DevSession::Error) { runner.send(:active_lifecycle_receipt_id, slug, 'delete') }
      assert_equal before, File.binread(path)
      payload['operations'] *= 2
      File.write(path, JSON.generate(payload))
      assert_raises(DevSession::Error) { runner.send(:active_lifecycle_receipt_id, slug, 'archive') }
      payload['operations'] = [record.merge('state' => 'complete')]
      File.write(path, JSON.generate(payload))
      assert_nil runner.send(:active_lifecycle_receipt_id, slug, 'archive')
      File.write(path, before.sub('"schema":2', '"schema":1,"schema":2'))
      assert_raises(DevSession::Error) { runner.send(:active_lifecycle_receipt_id, slug, 'archive') }
      File.write(path, '{')
      assert_raises(DevSession::Error) { runner.send(:active_lifecycle_receipt_id, slug, 'archive') }
    end
  end

  def test_lifecycle_codex_capture_codec_preserves_prelude_and_sidecar_ownership
    capture = {'incarnation' => 'a' * 64, 'revision' => 2**64 - 2, 'threadId' => 'current-root',
      'members' => [{'member' => 'implementer0', 'originalThreadId' => 'origin-member', 'threadId' => 'current-member'}]}
    assert WorkspaceCodexTargets.valid?(capture)
    copy = WorkspaceCodexTargets.copy(capture)
    copy['members'][0]['threadId'] = 'other'
    assert_equal 'current-member', capture['members'][0]['threadId']
    [nil, {}, capture.merge('revision' => 2.0), capture.merge('members' => nil),
      capture.merge('threadId' => ''), capture.merge('alias' => true),
      capture.merge('members' => capture['members'] * 2)].each do |bad|
      refute WorkspaceCodexTargets.valid?(bad)
    end
    unstarted = WorkspaceCodexTargets.copy(capture)
    unstarted['members'][0].merge!('originalThreadId' => nil, 'threadId' => nil)
    refute WorkspaceCodexTargets.valid?(unstarted)
    assert WorkspaceCodexTargets.valid?(unstarted, allow_unstarted: true)
    marker = {'schema' => 1, 'workspace' => '/workspace', 'slug' => 'bound',
      'registry_id' => '11111111-1111-4111-8111-111111111111', 'retained_thread_id' => 'origin-root',
      'tracking_identity' => {'dev' => 1, 'ino' => 2}}
    prelude = marker.merge('operation' => 'archive', 'operation_id' => 'b' * 64, 'mode' => 'archived',
      'force' => nil, 'automatic' => false, 'resource_ids' => [], 'phase' => 'services_pending',
      'created_at' => '2026-11-25T12:00:00Z', 'updated_at' => '2026-11-25T12:00:00Z',
      'codex_targets' => WorkspaceCodexTargets.copy(capture))
    WorkspaceSessionServices.validate_prelude!(prelude, marker, {'resources' => []})
    assert_raises(WorkspaceSessionServices::Error) { WorkspaceSessionServices.validate_prelude!(prelude.merge('codex_targets' => nil), marker, {'resources' => []}) }
    binding = {'workspace' => '/workspace', 'slug' => 'bound', 'operation_id' => 'b' * 64,
      'mode' => 'archived', 'finalized_at' => '2026-11-25T12:00:00Z',
      'target_tracking_sha256' => 'c' * 64, 'retained_thread_id' => 'origin-root', 'codex_targets' => capture}
    cleanup = DevSession::ArchiveCleanup.allocate
    frozen = cleanup.send(:captured_binding, binding)
    frozen['codex_targets']['members'][0]['threadId'] = 'other'
    assert_equal 'current-member', binding['codex_targets']['members'][0]['threadId']
    sidecar = binding.merge('inventory' => {})
    cleanup.send(:match_journal!, sidecar, binding.merge('proven_heads' => {}))
    assert_raises(DevSession::Error) { cleanup.send(:match_journal!, sidecar, binding.reject { |key, _| key == 'codex_targets' }.merge('proven_heads' => {})) }
    with_workspace do |workspace|
      runner = runner_for(workspace)
      slug = '2026-11-25-captured-journal'
      common = {'slug' => slug, 'workspace' => workspace, 'operation_id' => 'b' * 64,
        'phase' => 'prepared', 'retained_thread_id' => 'origin-root', 'target_tracking_sha256' => 'c' * 64}
      archive = common.merge('schema' => 2, 'mode' => 'complete', 'proven_heads' => {}, 'finalized_at' => '2026-11-25T12:00:00Z')
      revive = common.merge('schema' => 3, 'lifecycle' => 'complete', 'legacy_without_portal' => false,
        'abandoned_confirmed' => true, 'portal_sha256' => 'd' * 64)
      %w[plan_sha256 state_sha256 target_state_sha256 target_portal_sha256].each { |key| revive[key] = 'e' * 64 }
      {'archive' => archive, 'revive' => revive}.each do |operation, legacy|
        path = runner.send(:lifecycle_journal_file, slug, operation)
        FileUtils.mkdir_p(File.dirname(path), mode: 0o700)
        record = legacy.merge('codex_targets' => WorkspaceCodexTargets.copy(capture))
        runner.send(:write_lifecycle_journal, path, record, command: operation, create: false)
        loaded = runner.send("load_#{operation}_journal", slug)
        assert_equal(record, loaded)
        assert_equal(2**64 - 2, loaded.fetch('codex_targets').fetch('revision'))
        assert_equal('origin-root', loaded.fetch('retained_thread_id'))
        record['codex_targets']['members'][0]['threadId'] = 'changed-memory'
        assert_equal('current-member', runner.send("load_#{operation}_journal", slug).dig('codex_targets', 'members', 0, 'threadId'))
        [nil, {}, capture.merge('members' => nil), capture.merge('revision' => 2.0)].each do |bad|
          File.write(path, JSON.generate(legacy.merge('codex_targets' => bad)), mode: 'w', perm: 0o600)
          assert_raises(DevSession::Error) { runner.send("load_#{operation}_journal", slug) }
        end
        duplicate = JSON.generate(legacy.merge('codex_targets' => capture)).sub('"revision":18446744073709551614', '"revision":1,"revision":2')
        File.write(path, duplicate, mode: 'w', perm: 0o600)
        assert_raises(DevSession::Error) { runner.send("load_#{operation}_journal", slug) }
        assert_raises(DevSession::Error) do
          runner.send(:write_lifecycle_journal, path, legacy.merge('pi' => {}, 'codex_targets' => capture), command: operation, create: false)
        end
        runner.send(:write_lifecycle_journal, path, legacy, command: operation, create: false)
        assert_equal(JSON.generate(legacy) + "\n", File.binread(path), 'legacy absence changed its saved format')
        refute(runner.send("load_#{operation}_journal", slug).key?('codex_targets'))
      end
    end
  end

  def test_session_services_wait_for_readers_before_run_and_stop
    [false, true].each do |pi|
      with_services_fixture(pi:) do |runner, manager, workspace, slug|
        id = SecureRandom.uuid
        %w[run stop].each do |action|
          files = services_files(runner, slug)
          before = files.values.to_h { |path| [path, File.file?(path) ? File.binread(path) : nil] }
          manager.calls.clear
          operation = -> { action == 'run' ? launch_service(runner, workspace, slug, id:) : runner.service_action(slug, as_is: true, action:, id:) }
          with_service_reader_wait(runner, slug, action: operation) do |holder, worker|
            assert worker.alive?
            assert_empty manager.calls
            assert_equal before, before.keys.to_h { |path| [path, File.file?(path) ? File.binread(path) : nil] }
            holder.flock(File::LOCK_UN)
            result = Timeout.timeout(5) { worker.value }
            assert_kind_of Hash, result
            assert_equal action == 'run' ? 1 : 0, result['count']
            assert_equal 1, manager.calls.count { |argv| action == 'run' ? argv.first == 'systemd-run' : argv[2] == 'stop' }
          end
        end
      end
    end
  end

  def test_session_services_exclusive_session_holder_keeps_cli_busy_without_effects
    [false, true].each do |pi|
      with_services_fixture(pi:) do |runner, manager, workspace, slug|
        id = SecureRandom.uuid
        launch_service(runner, workspace, slug, id:)
        files = services_files(runner, slug)
        before = files.values.select { |path| File.file?(path) }.to_h { |path| [path, File.binread(path)] }
        manager.calls.clear
        File.open(runner.send(:session_lock_file, slug), File::RDWR) do |holder|
          holder.flock(File::LOCK_EX)
          %w[run stop].each do |action|
            args = ['service', action, slug, '--as-is', '--id', id, '--json']
            args += ['--name', 'preview', '--cwd', File.join(workspace, 'work', slug), '--', '/bin/server'] if action == 'run'
            output, errors = StringIO.new, StringIO.new
            cli = DevSession::CLI.new(args, out: output, err: errors, env: {})
            cli.define_singleton_method(:runner) { runner }
            assert_equal 75, cli.run
            assert_empty output.string
            assert_includes errors.string, 'another dev-session command is changing'
          end
        end
        assert_empty manager.calls
        assert_equal before, before.keys.to_h { |path| [path, File.binread(path)] }
      end
    end
  end

  def test_pi_session_services_reader_wait_rechecks_binding_before_launch
    with_services_fixture(pi: true) do |runner, manager, workspace, slug, records, paths, authority_path|
      with_service_reader_wait(runner, slug, action: -> { launch_service(runner, workspace, slug) }) do |holder, worker|
        records[:binding]['revision'] += 1
        File.write(paths[:binding], JSON.generate(records[:binding]))
        authority = JSON.parse(File.read(authority_path)).merge('binding_revision' => records[:binding]['revision'])
        File.write(authority_path, JSON.generate(authority))
        holder.flock(File::LOCK_UN)
        error = Timeout.timeout(5) { worker.value }
        assert_instance_of DevSession::Error, error
        assert_includes error.message, 'session backend changed'
        assert_empty manager.calls
        services_files(runner, slug).values.each { |path| refute_path_exists path }
      end
    end
  end

  def test_session_services_interrupted_reader_wait_releases_access_without_launch
    [false, true].each do |pi|
      with_services_fixture(pi:) do |runner, manager, workspace, slug|
        with_service_reader_wait(runner, slug, action: -> { launch_service(runner, workspace, slug) }) do |holder, worker|
          worker.kill
          Timeout.timeout(5) { worker.join }
          assert_nil runner.instance_variable_get(:@held_slug_lock)
          holder.flock(File::LOCK_UN)
          ['creation', nil].each do |kind|
            path = runner.send(:session_lock_file, slug, **(kind ? {kind:} : {}))
            File.open(path, File::RDWR) { |probe| assert probe.flock(File::LOCK_EX | File::LOCK_NB) }
          end
          assert_empty manager.calls
          services_files(runner, slug).values.each { |path| refute_path_exists path }
        end
      end
    end
  end

  def test_session_services_manager_environment_is_forwarded_without_changing_caller
    runtime = "/run/user/#{Process.euid}"
    [{}, {'XDG_RUNTIME_DIR' => '', 'DBUS_SESSION_BUS_ADDRESS' => ''},
     {'XDG_RUNTIME_DIR' => '/shared/runtime'},
     {'DBUS_SESSION_BUS_ADDRESS' => 'unix:path=/shared/bus'},
     {'XDG_RUNTIME_DIR' => '/shared/runtime', 'DBUS_SESSION_BUS_ADDRESS' => 'unix:abstract=fixture'}].each do |configured|
      with_services_fixture(pi: true) do |runner, manager, workspace, slug|
        caller_env = runner.instance_variable_get(:@env)
        caller_env.merge!(configured)
        before = caller_env.dup
        shared = File.join(workspace, 'work', slug)
        wrapper = File.join(shared, 'service.sh')
        File.write(wrapper, "#!/bin/sh\nexport TMPDIR=#{shared.shellescape}\nexec /bin/server \"$@\"\n")
        argv = [wrapper, "--config=#{File.join(shared, 'service.conf')}"]
        result = launch_service(runner, workspace, slug, argv:)
        id = result['services'].first['id']
        runner.service_action(slug, as_is: true, action: 'list')
        runner.service_action(slug, as_is: true, action: 'stop', id:)
        expected_runtime = configured['XDG_RUNTIME_DIR'].to_s.empty? ? runtime : configured['XDG_RUNTIME_DIR']
        expected_bus = configured['DBUS_SESSION_BUS_ADDRESS'].to_s.empty? ? "unix:path=#{expected_runtime}/bus" : configured['DBUS_SESSION_BUS_ADDRESS']
        refute_empty manager.environments
        manager.environments.each do |environment|
          assert_equal before.merge('XDG_RUNTIME_DIR' => expected_runtime, 'DBUS_SESSION_BUS_ADDRESS' => expected_bus), environment
        end
        assert_equal before, caller_env
        stored = JSON.parse(File.read(services_files(runner, slug)[:registry]))['resources'].first
        assert_equal shared, stored['cwd']
        assert_equal argv, stored['argv']
      end
    end
  end

  def test_session_services_manager_admission_preserves_absent_or_empty_registration_and_uuid_recovery
    [false, true].each do |registered|
      with_services_fixture(pi: true) do |runner, manager, workspace, slug|
        store = runner.session_services(slug)
        if registered
          store.send(:initialize_registry!)
          store.send(:initialize_empty_registry!)
        end
        files = services_files(runner, slug)
        before = files.values.to_h { |path| [path, File.file?(path) ? File.binread(path) : nil] }
        id = SecureRandom.uuid
        manager.unavailable = true
        error = assert_raises(DevSession::Error) { launch_service(runner, workspace, slug, id:) }
        assert_equal 'service manager is unavailable; no launch was requested', error.message
        assert_instance_of WorkspaceSessionServices::Error, error.cause
        assert_instance_of DevSession::CommandError, error.cause.cause
        assert_equal before, before.keys.to_h { |path| [path, File.file?(path) ? File.binread(path) : nil] }
        refute manager.calls.any? { |argv| argv.first == 'systemd-run' }
        assert_empty manager.units

        manager.unavailable = false
        manager.lost_reply = true
        assert_raises(DevSession::Error) { launch_service(runner, workspace, slug, id:) }
        manager.lost_reply = false
        assert_equal 'running', launch_service(runner, workspace, slug, id:)['services'].first['phase']
        assert_equal 1, manager.calls.count { |argv| argv.first == 'systemd-run' }
        calls = manager.calls.length
        assert_raises(DevSession::Error) { launch_service(runner, workspace, slug, id:, label: 'changed') }
        assert_equal calls, manager.calls.length
        assert_equal 0, runner.service_action(slug, as_is: true, action: 'stop', id:)['count']
      end
    end
  end

  def test_pi_session_services_run_retry_list_and_stop_preserve_creation_without_native_or_tmux
    [false, true].each do |fork|
      with_services_fixture(pi: true, fork:) do |runner, manager, workspace, slug, records, paths, authority_path|
        original = paths.to_h { |key, path| [key, File.binread(path)] }
        manager.before_launch = lambda do
          %w[creation session].each do |kind|
            path = runner.send(:session_lock_file, slug, **(kind == 'creation' ? {kind: 'creation'} : {}))
            File.open(path, File::RDONLY) { |file| refute file.flock(File::LOCK_EX | File::LOCK_NB) }
          end
        end
        id = SecureRandom.uuid
        manager.lost_reply = true
        assert_raises(DevSession::Error) { launch_service(runner, workspace, slug, id:) }
        manager.lost_reply = false
        assert_equal 'running', launch_service(runner, workspace, slug, id:)['services'].first['phase']
        assert_equal 1, manager.calls.count { |argv| argv.first == 'systemd-run' }
        assert_equal 1, runner.service_action(slug, as_is: true, action: 'list')['count']
        marker = JSON.parse(File.read(services_files(runner, slug)[:marker]))
        assert_nil marker['retained_thread_id']
        stat = File.stat(File.join(workspace, 'work', slug))
        assert_equal({'dev' => stat.dev, 'ino' => stat.ino}, marker['tracking_identity'])

        # A current successor runtime still owns the original completed creation.
        File.unlink(paths[:receipt])
        records[:binding]['revision'] += 1
        File.write(paths[:binding], JSON.generate(records[:binding]))
        authority = JSON.parse(File.read(authority_path))
        authority['binding_revision'] += 1
        authority['generation'] = '7' * 64
        File.write(authority_path, JSON.generate(authority))
        assert_equal 'running', launch_service(runner, workspace, slug, id:)['services'].first['phase']
        assert_equal 1, manager.calls.count { |argv| argv.first == 'systemd-run' }
        assert_equal 0, runner.service_action(slug, as_is: true, action: 'stop', id:)['count']
        assert_equal 0, runner.service_action(slug, as_is: true, action: 'list')['count']
        original.each { |key, bytes| assert_equal bytes, File.binread(paths[key]) unless [:receipt, :binding].include?(key) }
      end
    end
  end

  def test_snajpagent_session_services_run_retry_stop_and_cleanup_use_the_registered_owner
    with_snajpagent_services_fixture(installed_cli: true) do |runner, manager, workspace, slug, binding_path, manifest_path, proof, invoke|
      original = [binding_path, manifest_path].to_h { |path| [path, File.binread(path)] }
      id = SecureRandom.uuid
      run = lambda do |resource, status: 0|
        invoke.call('run', slug, '--as-is', '--id', resource, '--name', 'preview', '--json', '--', '/bin/server', status:)
      end
      result = run.call(id)
      assert_equal('running', result['services'].first['phase'])
      assert_equal(1, run.call(id)['count'])
      assert_equal(1, manager.calls.count { |argv| argv.first == 'systemd-run' })
      assert_equal(1, invoke.call('list', slug, '--as-is', '--json')['count'])
      assert_equal(2, proof[:calls].length, 'list must not seek Ready admission')
      assert_equal(0, invoke.call('stop', slug, '--as-is', '--id', id, '--json')['count'])
      assert_equal(3, proof[:calls].length)

      cleanup_id = SecureRandom.uuid
      run.call(cleanup_id)
      files = services_files(runner, slug)
      marker = JSON.parse(File.binread(files[:marker]))
      assert_nil(marker['retained_thread_id'])
      stat = File.stat(File.dirname(manifest_path))
      assert_equal({'dev' => stat.dev, 'ino' => stat.ino}, marker['tracking_identity'])

      journal = {'workspace' => workspace, 'slug' => slug, 'operation_id' => 'f' * 64, 'mode' => 'archived'}
      runner.define_singleton_method(:service_bind_lifecycle) { |_slug, _operation, _id, &write| write.call }
      manager.residual = true
      assert_raises(WorkspaceSessionServices::Error) do
        runner.send(:service_cleanup_guard!, slug, journal:, operation: 'archive')
      end
      assert_equal('services_pending', JSON.parse(File.binread(files[:prelude]))['phase'])
      manager_calls = manager.calls.length
      assert_includes(run.call(SecureRandom.uuid, status: 1), 'session archive is unfinished')
      assert_equal(manager_calls, manager.calls.length)
      proof_calls = proof[:calls].length
      manager.residual = false
      runner.send(:service_cleanup_guard!, slug, journal:, operation: 'archive')
      assert_equal(proof_calls, proof[:calls].length, 'cleanup uses its original registry ownership')
      refute_path_exists(files[:prelude])
      assert_empty(manager.units)
      assert_equal([id, cleanup_id].sort, invoke.call('list', slug, '--as-is', '--json')['history'].map { |row| row['id'] }.sort)
      original.each { |path, bytes| assert_equal(bytes, File.binread(path)) }

      # A delete retry after moving tracking still has to verify and transfer
      # retired registrations before it clears their active paths.
      recovery = File.join(runner.send(:removal_recovery_root), "fixture-#{slug}-removal")
      FileUtils.mkdir_p(recovery, mode: 0o700)
      removal = {'workspace' => workspace, 'slug' => slug, 'operation_id' => '0' * 64, 'force' => false,
                 'recovery' => recovery, 'tracking' => 'work', 'snajpagent' => {'phase' => 'drained'},
                 'snajpagent_tracking' => {'device' => stat.dev, 'inode' => stat.ino,
                                         'manifest_sha256' => Digest::SHA256.file(manifest_path).hexdigest}}
      moved = File.join(recovery, 'work')
      File.rename(File.dirname(manifest_path), moved)
      runner.instance_variable_set(:@service_removal, removal)
      saved_manifest = File.join(moved, 'portal.yml')
      File.write(saved_manifest, "# changed\n", mode: 'a')
      assert_raises(DevSession::Error) do
        runner.send(:service_cleanup_guard!, slug, journal: removal, operation: 'delete')
      end
      File.binwrite(saved_manifest, original.fetch(manifest_path))
      manager_calls = manager.calls.length
      runner.send(:service_cleanup_guard!, slug, journal: removal, operation: 'delete')
      runner.send(:preserve_removed_services!, slug, removal)
      assert_equal(manager_calls, manager.calls.length)
      assert_path_exists(File.join(recovery, 'services-marker.json'))
      assert_path_exists(File.join(recovery, 'services-registry.json'))
      files.each_value { |path| refute_path_exists(path) }
    end
  end

  def test_snajpagent_session_service_effects_refuse_missing_or_changed_ready_evidence
    with_snajpagent_services_fixture do |runner, manager, workspace, slug, binding_path, _manifest, proof|
      proof[:response] = "held\n"
      assert_raises(DevSession::Error) { launch_service(runner, workspace, slug) }
      services_files(runner, slug).each_value { |path| refute_path_exists(path) }
      assert_empty(manager.calls)

      proof[:response] = "ready\n"
      id = SecureRandom.uuid
      launch_service(runner, workspace, slug, id:)
      files = services_files(runner, slug).values_at(:marker, :registry)
      original = files.to_h { |path| [path, File.binread(path)] }
      count = manager.calls.length
      stop = -> { runner.service_action(slug, as_is: true, action: 'stop', id:) }
      with_service_reader_wait(runner, slug, action: stop) do |holder, worker|
        binding = JSON.parse(File.binread(binding_path))
        binding['revision'] += 1
        File.write(binding_path, JSON.generate(binding))
        holder.flock(File::LOCK_UN)
        error = Timeout.timeout(5) { worker.value }
        assert_instance_of(DevSession::Error, error)
        assert_includes(error.message, 'session backend changed or conflicts')
      end
      ordinary_authority = runner.send(:authority_file, slug)
      File.write(ordinary_authority, '{}', perm: 0o600)
      error = assert_raises(DevSession::Error, &stop)
      assert_includes(error.message, 'session backend changed or conflicts')
      File.unlink(ordinary_authority)
      File.unlink(binding_path)
      assert_raises(DevSession::Error, &stop)
      assert_equal(count, manager.calls.length)
      original.each { |path, bytes| assert_equal(bytes, File.binread(path)) }
    end
  end

  def test_pi_session_services_refuse_invalid_admission_before_manager_or_registry_changes
    %w[completion companion manifest schema tracking incarnation inode authority missing_authority binding provider lifecycle creation_wait session_wait].each do |fault|
      with_services_fixture(pi: true) do |runner, manager, workspace, slug, records, paths, authority_path|
        id = SecureRandom.uuid
        launch_service(runner, workspace, slug, id:)
        files = services_files(runner, slug)
        before = files.values.select { |path| File.file?(path) }.to_h { |path| [path, File.binread(path)] }
        manager.calls.clear
        manifest = File.join(workspace, 'work', slug, 'portal.yml')
        case fault
        when 'completion', 'companion' then File.unlink(paths[fault == 'completion' ? :completion : :intent])
        when 'manifest' then File.unlink(manifest)
        when 'schema'
          data = YAML.safe_load(File.read(manifest)); data['schema'] = 5
          File.write(manifest, YAML.dump(data))
        when 'tracking' then File.write(File.join(workspace, 'work', slug, 'state.md'), "---\nlifecycle: archived\n---\n")
        when 'incarnation'
          File.write(paths[:binding], JSON.generate(records[:binding].merge('session_incarnation' => 'f' * 64)))
        when 'inode'
          File.write(paths[:completion], JSON.generate(records[:completion].merge('trackingInode' => records[:completion]['trackingInode'] + 1)))
        when 'authority' then File.write(authority_path, JSON.generate(JSON.parse(File.read(authority_path)).merge('state' => 'starting')))
        when 'missing_authority' then File.unlink(authority_path)
        when 'binding' then File.unlink(paths[:binding])
        when 'provider'
          runner.instance_variable_get(:@env)['DEV_WORKSPACE_NAME'] = 'fixture'
          path = File.join(runner.instance_variable_get(:@workspace_state_root), 'providers/fixture/state.json')
          FileUtils.mkdir_p(File.dirname(path))
          File.write(path, JSON.generate('schema' => 2, 'workspace' => 'fixture', 'root' => workspace,
            'socket' => runner.instance_variable_get(:@codex_socket), 'operation' => {'phase' => 'applying'}), mode: 'w', perm: 0600)
        when 'lifecycle'
          path = runner.send(:lifecycle_journal_file, slug, 'archive')
          FileUtils.mkdir_p(File.dirname(path)); File.write(path, '{}')
        when 'creation_wait', 'session_wait'
          original_lock = runner.method(:with_host_lock)
          lock_path = runner.send(:session_lock_file, slug, **(fault == 'creation_wait' ? {kind: 'creation'} : {}))
          runner.define_singleton_method(:with_host_lock) do |path, *args, **options, &block|
            original_lock.call(path, *args, **options) do |file|
              if path == lock_path
                changed = JSON.parse(File.read(paths[:binding]))
                changed['revision'] += 1
                File.write(paths[:binding], JSON.generate(changed))
                authority = JSON.parse(File.read(authority_path)).merge('binding_revision' => changed['revision'])
                File.write(authority_path, JSON.generate(authority))
              end
              block.call(file)
            end
          end
        end
        runner.define_singleton_method(:session_services) { |_slug| raise Minitest::Assertion, 'invalid admission reached service Store' }
        %w[run stop].each do |action|
          error = assert_raises(fault == 'provider' ? RuntimeError : DevSession::Error, fault) do
            action == 'run' ? launch_service(runner, workspace, slug) : runner.service_action(slug, as_is: true, action:, id:)
          end
          assert_includes error.message, 'provider transition' if fault == 'provider'
          assert_empty manager.calls, fault
          assert_equal before, before.keys.to_h { |path| [path, File.binread(path)] }, fault
        end
      end
    end
  end

  def test_session_services_service_registration_is_durable_before_native_launch_and_projects_only_allowlisted_fields
    with_services_fixture do |runner, manager, workspace, slug|
      manager.before_launch = lambda do
        files = services_files(runner, slug)
        marker = JSON.parse(File.read(files[:marker]))
        registry = JSON.parse(File.read(files[:registry]))
        assert_equal 'ready', marker['state']
        assert_equal 'starting', registry.fetch('resources').first['phase']
        assert_equal marker['registry_id'], registry['registry_id']
        assert_equal 0o600, File.stat(files[:registry]).mode & 0o777
      end
      result = launch_service(runner, workspace, slug)
      assert_equal 1, result['count']
      assert_equal true, result['countKnown']
      assert_equal 'running', result['services'].first['state']
      assert_equal %w[error id label observedAt phase retiredAt state], result['services'].first.keys.sort
      refute_includes JSON.generate(result), 'private-fixture'
      refute_includes JSON.generate(result), 'ControlGroup'
      assert_equal({ required: true, pending: [] }, WorkspaceSessionServices.requirements(workspace:, state_root: runner.instance_variable_get(:@workspace_state_root)))
    end
  end

  def test_session_services_service_request_id_reconciles_lost_reply_without_duplicate_launch
    with_services_fixture do |runner, manager, workspace, slug|
      id = SecureRandom.uuid
      manager.lost_reply = true
      assert_raises(DevSession::Error) { launch_service(runner, workspace, slug, id:) }
      manager.lost_reply = false
      result = launch_service(runner, workspace, slug, id:)
      assert_equal 'running', result['services'].first['phase']
      assert_equal 1, manager.calls.count { |argv| argv.first == 'systemd-run' }
      assert_raises(DevSession::Error) { launch_service(runner, workspace, slug, id:, label: 'changed') }
      assert_equal 1, manager.calls.count { |argv| argv.first == 'systemd-run' }
    end
  end

  def test_session_services_services_list_never_initializes_state_or_contacts_manager_for_untouched_session
    with_services_fixture do |runner, manager, workspace, slug|
      before = Dir.glob(File.join(workspace, '**', '*'), File::FNM_DOTMATCH).sort
      result = runner.service_action(slug, as_is: true, action: 'list')
      assert_equal false, result['registered']
      assert_equal 0, result['count']
      assert_empty manager.calls
      assert_equal before, Dir.glob(File.join(workspace, '**', '*'), File::FNM_DOTMATCH).sort
    end
  end

  def test_session_services_services_reader_keeps_known_membership_when_manager_unavailable_and_never_writes
    with_services_fixture do |runner, manager, workspace, slug|
      launch_service(runner, workspace, slug)
      files = services_files(runner, slug)
      before = files.values.select { |path| File.file?(path) }.to_h { |path| [path, [File.binread(path), File.stat(path).mtime]] }
      manager.unavailable = true
      result = runner.service_action(slug, as_is: true, action: 'list')
      assert_equal 1, result['count']
      assert_equal true, result['countKnown']
      assert_equal 'unknown', result['services'].first['state']
      assert_equal before, before.keys.to_h { |path| [path, [File.binread(path), File.stat(path).mtime]] }
    end
  end

  def test_session_services_ready_registration_loss_or_wrong_session_identity_fails_closed_without_discovery
    with_services_fixture do |runner, manager, workspace, slug|
      launch_service(runner, workspace, slug)
      files = services_files(runner, slug)
      original = File.binread(files[:registry])
      File.unlink(files[:registry])
      calls = manager.calls.length
      assert_raises(DevSession::Error) { runner.service_action(slug, as_is: true, action: 'list') }
      assert_raises(WorkspaceSessionServices::Error) { WorkspaceSessionServices.requirements(workspace:, state_root: runner.instance_variable_get(:@workspace_state_root)) }
      assert_equal calls, manager.calls.length
      File.write(files[:registry], original)
      File.chmod(0o600, files[:registry])
      marker = JSON.parse(File.read(files[:marker]))
      marker['tracking_identity']['ino'] += 1
      File.write(files[:marker], JSON.generate(marker))
      assert_raises(DevSession::Error) { runner.service_action(slug, as_is: true, action: 'list') }
    end
  end

  def test_session_services_initializing_registration_can_recover_without_losing_ready_missing_state_guarantee
    with_services_fixture do |runner, manager, workspace, slug|
      store = runner.session_services(slug)
      store.send(:initialize_registry!)
      refute File.exist?(store.files[:registry])
      id = SecureRandom.uuid
      launch_service(runner, workspace, slug, id:)
      assert_equal 1, manager.calls.count { |argv| argv.first == 'systemd-run' }
      assert_equal 'ready', JSON.parse(File.read(store.files[:marker]))['state']
    end
  end

  def test_session_services_stop_requires_exact_invocation_and_empty_descendant_cgroup_before_retirement
    with_services_fixture do |runner, manager, workspace, slug|
      result = launch_service(runner, workspace, slug)
      id = result['services'].first['id']
      unit = manager.units.keys.first
      manager.residual = true
      assert_raises(DevSession::Error) { runner.service_action(slug, as_is: true, action: 'stop', id:) }
      assert_equal 1, runner.service_action(slug, as_is: true, action: 'list')['count']
      original = manager.units[unit]['InvocationID']
      stops = manager.calls.count { |argv| argv[2] == 'stop' }
      [SecureRandom.hex(16), '', '0' * 32].each do |invalid|
        manager.units[unit]['InvocationID'] = invalid
        assert_raises(DevSession::Error) { runner.service_action(slug, as_is: true, action: 'stop', id:) }
        assert_equal stops, manager.calls.count { |argv| argv[2] == 'stop' }
      end
      manager.units[unit]['InvocationID'] = original
      manager.residual = false
      retired = runner.service_action(slug, as_is: true, action: 'stop', id:)
      assert_equal 0, retired['count']
      assert_equal 'retired', retired['history'].first['phase']
      manager.unavailable = true
      history = runner.service_action(slug, as_is: true, action: 'list')['history'].first
      assert_equal 'stopped', history['state']
      stored = JSON.parse(File.read(services_files(runner, slug)[:registry])).fetch('resources').first
      assert_equal stored['stopped_at'], history['observedAt']
      assert_equal true, WorkspaceSessionServices.requirements(workspace:, state_root: runner.instance_variable_get(:@workspace_state_root))[:required]
    end
  end

  def test_session_services_archive_cleanup_precedes_tracking_prune_and_retains_exact_prelude_on_failure
    with_services_fixture(archive: true) do |runner, manager, workspace, slug|
      id = SecureRandom.uuid
      launch_service(runner, workspace, slug, id:)
      asset = File.join(workspace, 'work', slug, 'launch-script.sh')
      File.write(asset, 'service dependency')
      manager.stop_observer = lambda do |_unit|
        assert File.file?(asset), 'tracking pruned before native stop'
        prelude = JSON.parse(File.read(services_files(runner, slug)[:prelude]))
        assert_equal 'archive', prelude['operation']
        assert_equal [id], prelude['resource_ids']
      end
      manager.residual = true
      error = assert_raises(DevSession::Error) { runner.archive(slug, as_is: true, explicit: true) }
      assert_instance_of WorkspaceSessionServices::Error, error.cause
      files = services_files(runner, slug)
      pending = JSON.parse(File.read(files[:prelude]))
      assert File.file?(asset)
      refute File.exist?(runner.send(:lifecycle_journal_file, slug, 'archive'))
      assert_raises(DevSession::Error) { runner.service_action(slug, as_is: true, action: 'run', id: SecureRandom.uuid, label: 'late', cwd: workspace, argv: ['/bin/server']) }
      manager.residual = false
      runner.archive(slug, as_is: true, explicit: true)
      refute File.exist?(files[:prelude])
      refute File.exist?(File.join(workspace, 'archive', slug, 'launch-script.sh'))
      manifest = YAML.safe_load(File.read(File.join(workspace, 'archive', slug, 'portal.yml')))
      assert_equal pending['operation_id'], manifest['archive_operation_id']
      assert_empty manager.units
      calls = manager.calls.length
      assert_equal 0, runner.service_action(slug, as_is: true, action: 'list')['count']
      assert_equal calls, manager.calls.length
      state_root = runner.instance_variable_get(:@workspace_state_root)
      assert_equal true, WorkspaceSessionServices.requirements(workspace:, state_root:)[:required]
      runner.revive(slug, as_is: true)
      assert_equal true, WorkspaceSessionServices.requirements(workspace:, state_root:)[:required]
      assert_equal 0, runner.service_action(slug, as_is: true, action: 'list')['count']
      assert_equal calls, manager.calls.length
    end
  end

  def test_session_services_cleanup_includes_all_registered_candidates_and_does_not_inspect_other_units
    with_services_fixture do |runner, manager, workspace, slug|
      3.times { |index| launch_service(runner, workspace, slug, label: "candidate #{index}") }
      calls_before = manager.calls.length
      store = runner.session_services(slug)
      operation_id = 'a' * 64
      store.prepare_cleanup!(operation: 'archive', operation_id:, mode: 'archived', force: nil, automatic: false)
      store.cleanup!
      assert_equal 3, manager.calls[calls_before..].count { |args| args[2] == 'stop' }
      assert_empty manager.units
      journal = { 'workspace' => workspace, 'slug' => slug, 'operation_id' => operation_id, 'mode' => 'archived' }
      store.handoff_cleanup!(journal:)
      assert_equal 3, store.public_status['history'].length
      manager.calls.each do |args|
        next unless args.first == 'systemctl'
        unit = args[2] == 'show' ? args[3] : args.last
        next if unit == '--property=ControlGroup'
        assert_match(/\Aworkspace-session-[0-9a-f-]+\.service\z/, unit)
      end
    end
  end

  def test_session_services_service_prelude_enforces_lifecycle_identity_and_existing_delete_force_upgrade
    with_services_fixture do |runner, _manager, workspace, slug|
      launch_service(runner, workspace, slug)
      store = runner.session_services(slug)
      options = { operation: 'delete', operation_id: 'a' * 64, mode: nil, force: false, automatic: false }
      store.prepare_cleanup!(**options)
      assert_raises(WorkspaceSessionServices::Error) { store.prepare_cleanup!(**options.merge(operation_id: 'b' * 64)) }
      store.prepare_cleanup!(**options.merge(force: true))
      assert_equal true, store.prelude['force']
      assert_raises(WorkspaceSessionServices::Error) { store.prepare_cleanup!(**options) }
      assert_raises(DevSession::Error) { runner.send(:reject_conflicting_lifecycle_journal!, slug, operation: 'revive') }
      assert_equal 'a' * 64, runner.send(:lifecycle_access_journal, slug, 'delete')
    end
  end

  def test_session_services_prelude_only_delete_keeps_fresh_location_preflight
    with_services_fixture do |runner, manager, workspace, slug|
      launch_service(runner, workspace, slug)
      store = runner.session_services(slug)
      operation_id = 'a' * 64
      store.prepare_cleanup!(operation: 'delete', operation_id:, mode: nil, force: false, automatic: false)
      nested = File.join(workspace, 'work', slug, 'private-recovery')
      runner.define_singleton_method(:removal_recovery_root_path) { nested }
      runner.define_singleton_method(:coordination_store) { raise 'fresh prelude-only deletion reached coordinator admission' }
      before = services_files(runner, slug).values.select { |path| File.file?(path) }.to_h { |path| [path, File.binread(path)] }
      calls = manager.calls.dup
      assert_equal(operation_id, runner.send(:lifecycle_access_journal, slug, 'delete'))

      error = assert_raises(DevSession::Error) { runner.delete(slug, as_is: true, force: false, operation_id:) }
      assert_includes(error.message, 'session deletion recovery root is inside session state')
      assert_equal(calls, manager.calls)
      before.each { |path, bytes| assert_equal(bytes, File.binread(path)) }
      refute(File.exist?(nested))
      refute(File.exist?(runner.send(:lifecycle_journal_file, slug, 'delete')))
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

  def test_session_services_managed_launch_changes_inactivity_token_but_reads_and_stop_do_not
    with_services_fixture do |runner, _manager, workspace, slug|
      result = launch_service(runner, workspace, slug)
      store = runner.session_services(slug)
      before = store.activity_token
      runner.service_action(slug, as_is: true, action: 'list')
      runner.service_action(slug, as_is: true, action: 'stop', id: result['services'].first['id'])
      assert_equal before, store.activity_token
      launch_service(runner, workspace, slug, label: 'new candidate')
      refute_equal before, store.activity_token
    end
  end

  def test_session_services_fast_exit_uses_durable_expected_cgroup_without_inventing_an_observation
    [true, :failed].each do |outcome|
      with_services_fixture do |runner, manager, workspace, slug|
        manager.fast_exit = outcome
        result = launch_service(runner, workspace, slug)
        assert_equal outcome == :failed ? 'failed' : 'exited', result['services'].first['state']
        files = services_files(runner, slug)
        row = JSON.parse(File.read(files[:registry])).fetch('resources').first
        assert_nil row['control_group']
        assert_equal '/fixture', row['manager_control_group']
        assert_equal "/fixture/app.slice/#{row['unit']}", row['expected_control_group']
        retired = runner.service_action(slug, as_is: true, action: 'stop', id: row['id'])
        assert_equal 0, retired['count']
      end
    end
  end

  def test_session_services_cgroup_mismatch_or_unobserved_absent_launch_cannot_retire
    with_services_fixture do |runner, manager, workspace, slug|
      manager.lost_reply = true
      id = SecureRandom.uuid
      assert_raises(DevSession::Error) { launch_service(runner, workspace, slug, id:) }
      manager.lost_reply = false
      unit = manager.units.keys.first
      group = manager.units[unit]['ControlGroup']
      manager.units[unit]['ControlGroup'] = '/unexpected/group'
      assert_raises(DevSession::Error) { runner.service_action(slug, as_is: true, action: 'stop', id:) }
      refute manager.calls.any? { |args| args[2] == 'stop' }
      manager.units.delete(unit)
      FileUtils.rm_r(File.join(workspace, '.test-cgroups', group))
      assert_raises(DevSession::Error) { runner.service_action(slug, as_is: true, action: 'stop', id:) }
      assert_equal 1, runner.service_action(slug, as_is: true, action: 'list')['count']
    end
  end

  def test_session_services_delete_transfers_retired_records_and_retries_partial_transfer
    with_services_fixture(archive: true) do |runner, manager, workspace, slug|
      launch_service(runner, workspace, slug)
      manager.residual = true
      error = assert_raises(DevSession::Error) { runner.delete(slug, as_is: true, force: true) }
      assert_instance_of WorkspaceSessionServices::Error, error.cause
      assert File.directory?(File.join(workspace, 'work', slug))
      assert File.file?(services_files(runner, slug)[:prelude])
      manager.residual = false
      files = services_files(runner, slug)
      original_fsync = runner.method(:fsync_directory)
      interrupted = false
      runner.define_singleton_method(:fsync_directory) do |path|
        original_fsync.call(path)
        if !interrupted && path == File.dirname(files[:marker]) &&
           !File.exist?(files[:marker]) && File.exist?(files[:registry])
          interrupted = true
          raise DevSession::Error, 'fixture interruption after first evidence unlink'
        end
      end
      assert_raises(DevSession::Error) { runner.delete(slug, as_is: true, force: true) }
      assert interrupted
      state_root = runner.instance_variable_get(:@workspace_state_root)
      assert_raises(WorkspaceSessionServices::Error) { WorkspaceSessionServices.requirements(workspace:, state_root:) }
      runner.delete(slug, as_is: true, force: true)
      files.each_value { |path| refute File.exist?(path) }
      recovery = Dir[File.join(workspace, '.xdg-state', 'dev-workspaces', 'removed', '*', '*')].first
      assert File.file?(File.join(recovery, 'services-marker.json'))
      assert File.file?(File.join(recovery, 'services-registry.json'))
      assert_empty manager.units
      assert_equal({ required: false, pending: [] }, WorkspaceSessionServices.requirements(workspace:, state_root:))
    end
  end

  def test_session_services_expired_stop_is_a_session_error_and_retry_preserves_recovery
    with_services_fixture(archive: true) do |runner, manager, workspace, slug|
      launch_service(runner, workspace, slug)
      manager.stop_observer = lambda do |_unit|
        runner.session_services(slug).send(:sleep, 0.2)
      end

      error = assert_raises(DevSession::Error) { runner.delete(slug, as_is: true, force: true) }
      assert_instance_of WorkspaceSessionServices::Error, error.cause
      assert_equal 'service observation deadline exceeded', error.cause.cause.message
      assert File.directory?(File.join(workspace, 'work', slug))
      assert File.file?(services_files(runner, slug)[:prelude])
      registry = JSON.parse(File.read(services_files(runner, slug)[:registry]))
      assert_equal 'stopping', registry.fetch('resources').first.fetch('phase')

      manager.stop_observer = nil
      runner.delete(slug, as_is: true, force: true)
      assert_empty manager.units
      services_files(runner, slug).each_value { |path| refute File.exist?(path) }
      recovery = removal_recovery(workspace, slug)
      assert File.file?(File.join(recovery, 'services-marker.json'))
      assert File.file?(File.join(recovery, 'services-registry.json'))
    end
  end

  def test_session_services_invalid_prelude_is_a_session_error_before_lifecycle_mutation
    with_services_fixture do |runner, manager, workspace, slug|
      launch_service(runner, workspace, slug)
      files = services_files(runner, slug)
      File.write(files[:prelude], '{}', mode: 'w', perm: 0o600)
      before = files.to_h { |key, path| [key, File.binread(path)] }
      calls = manager.calls.dup

      %w[archive delete].each do |operation|
        error = assert_raises(DevSession::Error) do
          operation == 'archive' ? runner.archive(slug, as_is: true, explicit: true) : runner.delete(slug, as_is: true, force: true)
        end
        assert_instance_of WorkspaceSessionServices::Error, error.cause
        assert_includes error.message, 'invalid service cleanup prelude'
        assert_equal before, files.to_h { |key, path| [key, File.binread(path)] }
        assert_equal calls, manager.calls
        refute File.exist?(runner.send(:lifecycle_journal_file, slug, operation))
      end
    end
  end

  def test_session_services_registration_preserves_private_directory_metadata_and_repairs_mode
    [0o700, 0o750].each do |mode|
      with_snajpagent_services_fixture do |runner, manager, workspace, slug|
        directory = File.dirname(services_files(runner, slug).fetch(:marker))
        FileUtils.mkdir_p(directory)
        File.chmod(mode, directory)
        before = File.stat(directory)
        # Sample before Tempfile creates an entry and changes directory ctime.
        sleep 0.02
        observed = nil
        before_write = TracePoint.new(:call) do |call|
          if call.defined_class == Tempfile && call.method_id == :initialize
            observed ||= File.stat(directory)
          end
        end
        before_write.enable(target_thread: Thread.current) { launch_service(runner, workspace, slug) }
        assert_equal 0o700, observed.mode & 0o777
        if mode == 0o700
          assert_equal before.ctime, observed.ctime
        else
          refute_equal before.ctime, observed.ctime
        end
        assert_equal 1, manager.calls.count { |argv| argv.first == 'systemd-run' }
      end
    end
  end

  def test_session_services_initialization_interruption_retries_the_same_intent_before_launch
    with_services_fixture do |runner, manager, workspace, slug|
      store = runner.session_services(slug)
      original = store.method(:write)
      interrupted = false
      store.define_singleton_method(:write) do |path, data|
        if !interrupted && path == files[:marker] && data['state'] == 'ready'
          interrupted = true
          raise WorkspaceSessionServices::Error, 'fixture interrupted before ready marker'
        end
        original.call(path, data)
      end
      id = SecureRandom.uuid
      options = { id:, label: 'preview', cwd: File.join(workspace, 'work', slug), argv: ['/bin/server'] }
      assert_raises(WorkspaceSessionServices::Error) { store.run!(**options) }
      refute manager.calls.any? { |args| args.first == 'systemd-run' }
      assert_equal 'initializing', JSON.parse(File.read(store.files[:marker]))['state']
      result = runner.session_services(slug).run!(**options)
      assert_equal id, result['services'].first['id']
      assert_equal 1, manager.calls.count { |args| args.first == 'systemd-run' }
    end
  end

  def test_session_services_busy_reader_and_oversized_launch_preserve_state
    with_services_fixture do |runner, manager, workspace, slug|
      launch_service(runner, workspace, slug)
      lock_path = runner.send(:session_lock_file, slug)
      File.open(lock_path, File::RDONLY) do |lock|
        lock.flock(File::LOCK_EX)
        assert_raises(DevSession::SessionBusyError) { runner.service_action(slug, as_is: true, action: 'list') }
      end
      files = services_files(runner, slug)
      before = File.binread(files[:registry])
      launches = manager.calls.count { |args| args.first == 'systemd-run' }
      assert_raises(DevSession::Error) { launch_service(runner, workspace, slug, argv: ['/bin/server', 'x' * WorkspaceSessionServices::MAX_BYTES]) }
      assert_equal before, File.binread(files[:registry])
      assert_equal launches, manager.calls.count { |args| args.first == 'systemd-run' }
    end
  end

  def test_session_services_readiness_detects_lost_ready_registry_without_native_effects
    with_services_fixture(archive: true) do |runner, manager, workspace, slug|
      launch_service(runner, workspace, slug)
      File.unlink(services_files(runner, slug)[:registry])
      calls = manager.calls.length
      result = runner.archive_check(slug, as_is: true)
      refute result['ready']
      assert result['blockers'].any? { |row| row['message'].include?('service registry is missing') }
      assert_equal calls, manager.calls.length
      assert File.directory?(File.join(workspace, 'work', slug))
    end
  end

  def test_session_services_automatic_scan_persists_launch_dimension_and_resumes_its_prelude
    with_services_fixture do |runner, manager, workspace, slug|
      portal = archive_fixture_env(workspace)
      runner.instance_variable_get(:@env).merge!(portal)
      runner.instance_variable_set(:@portal_command, Shellwords.split(portal.fetch(DevSession::ENV_PORTAL_COMMAND)))
      runner.instance_variable_set(:@codex_socket, '/run/test/codex.sock')
      runner.instance_variable_set(:@authority_dir, portal.fetch(DevSession::ENV_AUTHORITY_DIR))
      runner.instance_variable_get(:@env)['DEV_WORKSPACE_DEFER_TRACKING'] = '1'
      commit_archive_fixture(workspace, slug, lifecycle: 'active')
      configure_workspace_origin(workspace)
      runner.auto_archive_configure(true)
      predecessor_path = File.expand_path('../fixtures/auto-archive-before-session-services.rb', __dir__)
      predecessor = Module.new
      predecessor.module_eval(File.read(predecessor_path), predecessor_path)
      legacy = predecessor.const_get(:WorkspaceAutoArchive)
      old_store = legacy::Store.new(workspace:, state_root: runner.instance_variable_get(:@workspace_state_root))
      automatic_scan(runner)
      untouched = runner.auto_archive_store.session(slug)
      native_snapshot = runner.send(:auto_archive_snapshot, slug)
      assert_equal native_snapshot['activity_token'], untouched.dig('dimensions', 'activity')
      assert_equal untouched, old_store.session(slug)
      automatic_scan(runner)
      unchanged = runner.auto_archive_store.session(slug)
      assert_equal untouched['fingerprint'], unchanged['fingerprint']
      assert_equal untouched['idle_since'], unchanged['idle_since']
      age_automatic_session(runner, slug, 2 * 86_400)
      aged = runner.auto_archive_store.session(slug)['idle_since']
      launch_service(runner, workspace, slug)
      automatic_scan(runner)
      first = runner.auto_archive_store.session(slug)
      expected = Digest::SHA256.hexdigest(JSON.generate(['session-services-activity-v1', native_snapshot['activity_token'], runner.session_services(slug).activity_token]))
      assert_equal expected, first.dig('dimensions', 'activity')
      refute_equal aged, first['idle_since']
      assert_equal first, old_store.session(slug)
      automatic_scan(runner)
      assert_equal first['dimensions'], runner.auto_archive_store.session(slug)['dimensions']
      service_id = runner.service_action(slug, as_is: true, action: 'list')['services'].first['id']
      runner.service_action(slug, as_is: true, action: 'stop', id: service_id)
      automatic_scan(runner)
      retired = runner.auto_archive_store.session(slug)
      assert_equal first['idle_since'], retired['idle_since']
      assert_equal first['fingerprint'], retired['fingerprint']
      assert_equal retired, old_store.session(slug)
      # The exact predecessor can read the final record and naturally starts
      # fresh grace when its ordinary native token replaces the composite.
      later = Time.now.utc + 10
      old_result = legacy::Policy.observe(retired, native_snapshot, old_store.policy, later)
      assert_equal later.iso8601, old_result['idle_since']
      refute old_result['eligible']
      token_before_native_activity = runner.session_services(slug).activity_token
      age_automatic_session(runner, slug, 2 * 86_400)
      observer = Shellwords.split(portal.fetch(DevSession::ENV_PORTAL_COMMAND)).last
      File.write(observer, File.read(observer).sub('verified-threadless', 'verified-threadless-next'))
      automatic_scan(runner)
      native_changed = runner.auto_archive_store.session(slug)
      refute_equal expected, native_changed.dig('dimensions', 'activity')
      assert_equal token_before_native_activity, runner.session_services(slug).activity_token
      refute_equal first['activity_token'], native_changed['activity_token']
      expected = native_changed.dig('dimensions', 'activity')
      # Unknown registered state preserves the last composite rather than
      # replacing it with the native token while eligibility is blocked.
      registry_path = services_files(runner, slug)[:registry]
      registry_bytes = File.binread(registry_path)
      File.unlink(registry_path)
      automatic_scan(runner)
      unknown = runner.auto_archive_store.session(slug)
      assert_equal expected, unknown.dig('dimensions', 'activity')
      refute unknown['eligible']
      assert_includes unknown['unknown_dimensions'], 'services'
      File.write(registry_path, registry_bytes)
      File.chmod(0o600, registry_path)
      launch_service(runner, workspace, slug, label: 'next candidate')
      automatic_scan(runner)
      refute_equal expected, runner.auto_archive_store.session(slug).dig('dimensions', 'activity')
      age_automatic_session(runner, slug, 15 * 86_400)
      manager.residual = true
      automatic_scan(runner)
      state = runner.auto_archive_store.session(slug)
      assert state['operation'], state.inspect
      prelude = runner.session_services(slug).prelude
      assert_equal true, prelude['automatic']
      assert_equal state.dig('operation', 'id'), prelude['operation_id']
      manager.residual = false
      result = automatic_scan(runner).find { |row| row['slug'] == slug }
      assert_equal 'archived', result['result'], result.inspect
      assert File.directory?(File.join(workspace, 'archive', slug))
    end
  end

  def test_session_services_unsettled_native_job_blocks_retirement_until_retry
    with_services_fixture do |runner, manager, workspace, slug|
      result = launch_service(runner, workspace, slug)
      row = result['services'].first
      unit = manager.units.keys.first
      manager.units[unit]['Job'] = '41'
      assert_raises(DevSession::Error) { runner.service_action(slug, as_is: true, action: 'stop', id: row['id']) }
      assert manager.units.key?(unit)
      assert_equal 1, runner.service_action(slug, as_is: true, action: 'list')['count']
      manager.units[unit]['Job'] = ''
      assert_equal 0, runner.service_action(slug, as_is: true, action: 'stop', id: row['id'])['count']
    end
  end

  def test_session_services_explicit_zero_job_remains_compatible
    with_services_fixture do |runner, manager, workspace, slug|
      row = launch_service(runner, workspace, slug)['services'].first
      unit = manager.units.keys.fetch(0)
      manager.units[unit]['Job'] = '0'
      assert_equal 'running', runner.service_action(slug, as_is: true, action: 'list')['services'].first['state']
      assert_equal 0, runner.service_action(slug, as_is: true, action: 'stop', id: row['id'])['count']
    end
  end

  def test_session_services_missing_or_malformed_job_keeps_registration_for_retry
    [nil, "Job\n", "Job=null\n", "Job=unavailable\n", "Job= \n", "Job= 0\n", "Job=0 \n", "Job=01\n", "Job=41 pending\n"].each do |job_line|
      with_services_fixture do |runner, manager, workspace, slug|
        row = launch_service(runner, workspace, slug)['services'].first
        unit = manager.units.keys.fetch(0)
        capture = manager.method(:capture)
        manager.define_singleton_method(:capture) do |argv, **options|
          stdout, stderr, status = capture.call(argv, **options)
          if argv.include?('show') && argv.include?(unit)
            stdout = stdout.lines.reject { |line| line.start_with?('Job=') }.join + job_line.to_s
          end
          [stdout, stderr, status]
        end

        error = assert_raises(DevSession::Error) { runner.service_action(slug, as_is: true, action: 'stop', id: row['id']) }
        assert_instance_of WorkspaceSessionServices::Error, error.cause
        refute_nil error.cause.cause
        refute manager.calls.any? { |argv| argv.include?('stop') }
        retained = JSON.parse(File.read(services_files(runner, slug)[:registry])).fetch('resources').first
        assert_equal row['id'], retained['id']
        assert_equal 'running', retained['phase']
        assert_equal 'active', manager.units.fetch(unit)['ActiveState']

        job_line = "Job=\n"
        assert_equal 0, runner.service_action(slug, as_is: true, action: 'stop', id: row['id'])['count']
      end
    end
  end

  def test_session_services_unloaded_unit_still_requires_known_settled_job
    with_services_fixture do |runner, manager, workspace, slug|
      row = launch_service(runner, workspace, slug)['services'].first
      unit = manager.units.keys.fetch(0)
      group = manager.units[unit]['ControlGroup']
      manager.units[unit]['LoadState'] = 'not-found'
      FileUtils.rm_r(File.join(workspace, '.test-cgroups', group))

      ['41', nil].each do |job|
        if job
          manager.units[unit]['Job'] = job
        else
          manager.units[unit].delete('Job')
        end
        assert_raises(DevSession::Error) { runner.service_action(slug, as_is: true, action: 'stop', id: row['id']) }
        assert_equal 1, runner.service_action(slug, as_is: true, action: 'list')['count']
        refute manager.calls.any? { |argv| %w[stop reset-failed].include?(argv[2]) }
        retained = JSON.parse(File.read(services_files(runner, slug)[:registry])).fetch('resources').first
        assert_equal 'running', retained['phase']
      end

      manager.units[unit]['Job'] = ''
      assert_equal 0, runner.service_action(slug, as_is: true, action: 'stop', id: row['id'])['count']
    end
  end

  def test_session_services_cli_lists_untouched_session_and_reports_busy_without_json
    with_services_fixture do |runner, _manager, workspace, slug|
      env = { 'XDG_STATE_HOME' => File.join(workspace, '.xdg-state') }
      args = ['--workspace', workspace, 'service', 'list', slug, '--as-is', '--json']
      output, errors = StringIO.new, StringIO.new
      assert_equal 0, DevSession::CLI.new(args, out: output, err: errors, env:).run, errors.string
      assert_equal 0, JSON.parse(output.string)['count']
      launch_service(runner, workspace, slug)
      lock_path = runner.send(:session_lock_file, slug)
      File.open(lock_path, File::RDONLY) do |lock|
        lock.flock(File::LOCK_EX)
        output, errors = StringIO.new, StringIO.new
        assert_equal 75, DevSession::CLI.new(args, out: output, err: errors, env:).run
        assert_empty output.string
      end
    end
  end

  def test_session_services_requirements_refuses_unreadable_or_nondirectory_inventory_without_writes
    with_services_fixture do |runner, _manager, workspace, slug|
      root = runner.instance_variable_get(:@workspace_state_root)
      assert_equal({ required: false, pending: [] }, WorkspaceSessionServices.requirements(workspace:, state_root: root))
      inventory = File.dirname(services_files(runner, slug)[:registry])
      FileUtils.mkdir_p(File.dirname(inventory))
      File.write(inventory, 'ordinary configuration mistake')
      error = assert_raises(WorkspaceSessionServices::Error) { WorkspaceSessionServices.exists?(File.join(inventory, 'missing.json')) }
      assert_instance_of Errno::ENOTDIR, error.cause
      error = assert_raises(DevSession::Error) { runner.service_action(slug, as_is: true, action: 'list') }
      assert_instance_of WorkspaceSessionServices::Error, error.cause
      assert_instance_of Errno::ENOTDIR, error.cause.cause
      assert_raises(WorkspaceSessionServices::Error) { WorkspaceSessionServices.requirements(workspace:, state_root: root) }
      assert_equal 'ordinary configuration mistake', File.read(inventory)
      File.unlink(inventory)
      FileUtils.mkdir_p(inventory, mode: 0o700)
      File.chmod(0o000, inventory)
      unless File.readable?(inventory)
        assert_raises(WorkspaceSessionServices::Error) { WorkspaceSessionServices.requirements(workspace:, state_root: root) }
        assert_equal 0o000, File.stat(inventory).mode & 0o777
      end
      File.chmod(0o700, inventory)
      locks = File.join(workspace, 'worktrees', '.locks')
      FileUtils.mkdir_p(File.dirname(locks))
      File.write(locks, 'invalid lock inventory')
      assert_raises(WorkspaceSessionServices::Error) { WorkspaceSessionServices.requirements(workspace:, state_root: root) }
      assert_equal 'invalid lock inventory', File.read(locks)
    ensure
      File.chmod(0o700, inventory) if inventory && File.directory?(inventory)
    end
  end

  def test_session_services_empty_registration_retains_metadata_capability_requirement
    with_services_fixture do |runner, manager, workspace, slug|
      store = runner.session_services(slug)
      state_root = runner.instance_variable_get(:@workspace_state_root)
      store.send(:initialize_registry!)
      assert_equal true, WorkspaceSessionServices.requirements(workspace:, state_root:)[:required]
      assert_raises(DevSession::Error) { runner.require_service_root_creation_allowed!(slug) }
      store.send(:finish_initialization_without_launch!)
      assert_equal 0, store.public_status['count']
      assert_equal true, WorkspaceSessionServices.requirements(workspace:, state_root:)[:required]
      assert_raises(DevSession::Error) { runner.require_service_root_creation_allowed!(slug) }
      assert_empty manager.calls
    end
  end

  def test_session_services_first_conversation_refuses_live_and_retired_registration_before_mutation
    [false, true].each do |retired|
      with_services_fixture(archive: true) do |runner, manager, workspace, slug|
        service = launch_service(runner, workspace, slug)['services'].first
        runner.service_action(slug, as_is: true, action: 'stop', id: service['id']) if retired
        files = services_files(runner, slug).values_at(:marker, :registry) +
          %w[plan.md state.md portal.yml].map { |name| File.join(workspace, 'work', slug, name) }
        before = files.to_h { |path| [path, File.binread(path)] }
        effects = []
        guarded_steps = %i[select_sensitivity! prepare_revive_runtime_start! prepare_portal_creation_receipt!
          prepare_creation_journal prepare_provider_selection! create_portal_thread]
        guarded_steps.each do |name|
          runner.define_singleton_method(name) do |*args, **options|
            effects << name
            raise Minitest::Assertion, "first-root refusal reached #{name}"
          end
        end
        native_calls = manager.calls.length
        error = assert_raises(DevSession::Error) do
          runner.start(slug, as_is: true, new: false, attach: false, run_codex: true,
            goal_text: 'Create the first conversation.')
        end
        assert_includes error.message, 'cannot add a Codex conversation'
        assert_empty effects
        assert_equal before, files.to_h { |path| [path, File.binread(path)] }
        %w[creation start fork].each do |kind|
          refute File.exist?(File.join(workspace, 'worktrees', '.locks', "#{slug}.#{kind}.json"))
        end
        assert_equal native_calls, manager.calls.length
        guarded_steps.each { |name| runner.singleton_class.send(:remove_method, name) }
        assert_equal retired ? 0 : 1, runner.service_action(slug, as_is: true, action: 'list')['count']
        runner.service_action(slug, as_is: true, action: 'stop', id: service['id']) unless retired
        runner.archive(slug, as_is: true, explicit: true)
        runner.revive(slug, as_is: true)
        assert_nil runner.service_session_identity(slug)['retained_thread_id']
        assert_equal 0, runner.service_action(slug, as_is: true, action: 'list')['count']
        runner.delete(slug, as_is: true, force: true)
        assert_empty manager.units
      end
    end
  end

  def test_session_services_headless_start_and_absent_registration_retain_admission
    [false, true].each do |registered|
      with_services_fixture do |runner, _manager, workspace, slug|
        launch_service(runner, workspace, slug) if registered
        runner.define_singleton_method(:select_sensitivity!) do |*_args, **_options|
          raise DevSession::Error, 'fixture reached admitted start'
        end
        error = assert_raises(DevSession::Error) do
          runner.start(slug, as_is: true, new: false, attach: false, run_codex: !registered,
            goal_text: registered ? nil : 'Create the first conversation.')
        end
        assert_equal 'fixture reached admitted start', error.message
      end
    end
  end

  def test_session_services_same_retained_root_still_starts_without_rebinding_registration
    with_workspace do |workspace|
      slug = '2026-06-06-rooted-service-registration'
      runner, calls, out = ordinary_retained_runner_fixture(workspace, slug)
      store = runner.session_services(slug)
      store.send(:initialize_registry!)
      store.send(:finish_initialization_without_launch!)
      before = store.files.values_at(:marker, :registry).to_h { |path| [path, File.binread(path)] }
      runner.start(slug, as_is: true, new: false, attach: false, run_codex: true, json: true)
      assert_equal 'retained-root', JSON.parse(out.string)['threadId']
      assert_equal before, before.keys.to_h { |path| [path, File.binread(path)] }
      native = File.readlines(calls).map { |line| JSON.parse(line) }
      resume = native.find { |args| args[0, 2] == ['thread', 'create'] }
      assert_equal 'retained-root', resume.fetch(resume.index('--thread-id') + 1)
    end
  end

  def test_session_services_fork_refuses_registered_rootless_destination_before_initial_mutations
    with_services_fixture do |runner, manager, workspace, slug|
      launch_service(runner, workspace, slug)
      files = services_files(runner, slug).values_at(:marker, :registry) + [File.join(workspace, 'work', slug, 'portal.yml')]
      before = files.to_h { |path| [path, File.binread(path)] }
      %i[select_sensitivity! prepare_portal_creation_receipt! prepare_fork_journal!
         prepare_provider_selection! create_portal_fork].each do |name|
        runner.define_singleton_method(name) { |*_args, **_options| raise Minitest::Assertion, "fork refusal reached #{name}" }
      end
      calls = manager.calls.length
      error = assert_raises(DevSession::Error) { runner.fork('source', slug, as_is: true, json: true) }
      assert_includes error.message, 'cannot add a Codex conversation'
      assert_equal before, files.to_h { |path| [path, File.binread(path)] }
      refute File.exist?(runner.send(:fork_journal_file, slug))
      assert_equal calls, manager.calls.length
    end
  end

  def test_session_services_fork_rechecks_destination_after_admission_without_gating_source
    with_workspace do |workspace|
      source, destination = '2026-06-06-source-with-services', '2026-06-06-new-fork'
      runner, calls, = ordinary_retained_runner_fixture(workspace, source)
      store = runner.session_services(source)
      store.send(:initialize_registry!)
      store.send(:finish_initialization_without_launch!)
      source_bytes = store.files.values_at(:marker, :registry).to_h { |path| [path, File.binread(path)] }
      checked = []
      guard = runner.method(:require_service_root_creation_allowed!)
      runner.define_singleton_method(:require_service_root_creation_allowed!) do |slug|
        checked << slug
        guard.call(slug)
      end
      destination_bytes = nil
      runner.define_singleton_method(:resolve_portal_fork_settings) do |*_args, **_options|
        # Another admitted operation can establish tracking/registration while
        # fork's destination locks are released for source checks.
        ensure_tracking_files(destination)
        send(:ensure_portal_manifest, destination, tracking_only: true)
        registered = session_services(destination)
        registered.send(:initialize_registry!)
        registered.send(:finish_initialization_without_launch!)
        destination_bytes = registered.files.values_at(:marker, :registry).to_h { |path| [path, File.binread(path)] }
        [nil, nil]
      end
      %i[prepare_fork_journal! prepare_provider_selection! create_portal_fork].each do |name|
        runner.define_singleton_method(name) { |*_args, **_options| raise Minitest::Assertion, "fork recheck reached #{name}" }
      end
      error = assert_raises(DevSession::Error) { runner.fork(source, destination, as_is: true, json: true) }
      assert_includes error.message, 'cannot add a Codex conversation'
      assert_equal [destination, destination], checked
      assert_equal source_bytes, source_bytes.keys.to_h { |path| [path, File.binread(path)] }
      assert destination_bytes
      assert_equal destination_bytes, destination_bytes.keys.to_h { |path| [path, File.binread(path)] }
      refute File.exist?(runner.send(:fork_journal_file, destination))
      native = File.exist?(calls) ? File.readlines(calls).map { |line| JSON.parse(line) } : []
      refute native.any? { |args| args[0, 2] == ['thread', 'fork'] }
    end
  end
end
