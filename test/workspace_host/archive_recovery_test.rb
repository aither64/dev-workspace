# frozen_string_literal: true

require_relative '../support/workspace_host_test_case'
require_relative '../support/pi_creation_fixture'
require_relative 'suspension_test'

class WorkspaceHostTest < Minitest::Test
  include PiCreationFixture

  def test_terminal_pi_delete_candidate_uses_real_ruby_go_admission
    binary = ENV['PI_DELETE_RECOVERY_GO_FIXTURE']
    skip 'the owning Go CLI fixture supplies its executable' unless binary
    with_transition_host do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths[:source]]))
      predecessor = File.realpath(host.instance_variable_get(:@profile))
      candidate = make_package(paths[:root], 'pi-delete-candidate')
      [predecessor, candidate].each do |root|
        File.write(File.join(root, 'share/workspace-portal/runtime-contract.json'), JSON.generate(DevWorkspaceHost::RUNTIME_CONTRACT))
      end
      FileUtils.cp(binary, File.join(candidate, 'bin/workspace-portal'))
      File.chmod(0700, File.join(candidate, 'bin/workspace-portal'))
      source = File.expand_path('../../libexec/dev-session', __dir__)
      executor = File.join(candidate, 'libexec/workspace-portal/dev-session')
      FileUtils.mkdir_p(File.dirname(executor))
      File.write(executor, "#!#{RbConfig.ruby}\nload #{source.inspect}\nexit DevSession::CLI.new(ARGV).run\n")
      File.chmod(0700, executor)
      host.candidate = candidate
      host.executing_package = candidate
      host.instance_variable_get(:@env)['PI_DELETE_RECOVERY_CLI_CHILD'] = '1'
      host.define_singleton_method(:require_coordination_profile_claim!) do |value|
        raise 'wrong candidate claim scope' unless value == candidate
        events << [:recovery_claim, value]
      end
      entry = host.send(:registry).entries.first
      runtime = host.send(:instance_runtime, entry)
      require_relative '../support/dev_session_test_case'
      require_relative '../dev_session/lifecycle_commands_test'
      fixture = Class.new(DevSessionTest) { include PiCreationFixture }.new('fixture')
      f = fixture.send(:pi_lifecycle_fixture, entry.fetch('root'), fork: false,
        state_root: host.instance_variable_get(:@state), authority_dir: runtime.fetch(:authority))
      runner, slug = f.values_at(:runner, :slug)
      operation = '8' * 64
      moved = false
      runner.define_singleton_method(:move_to_removal_recovery!) do |a, b, name|
        super(a, b, name)
        if name == 'companion.json' && !moved
          moved = true
          raise DevSession::Error, 'partial selectors'
        end
      end
      assert_raises(DevSession::Error) { runner.delete(slug, as_is: true, force: true, operation_id: operation) }
      journal = runner.send(:lifecycle_journal_file, slug, 'delete')
      original = JSON.parse(File.read(journal))
      # Ordinary bookkeeping belongs to the selected package, even while the
      # candidate executes the original terminal Pi finalization.
      communication = File.join(host.instance_variable_get(:@state), 'session-communication', Digest::SHA256.hexdigest(entry.fetch('root')), 'state.json')
      FileUtils.mkdir_p(File.dirname(communication))
      File.write(communication, JSON.generate('schema' => 1, 'workspace' => entry.fetch('root'), 'grants' => [], 'messages' => []), mode: 'w', perm: 0600)
      selected_calls = File.join(paths[:root], 'selected-helper-calls.jsonl')
      File.write(File.join(predecessor, 'bin/workspace-portal'), <<~RUBY)
        #!#{RbConfig.ruby}
        require 'json'
        abort 'unexpected selected helper action' unless ARGV.first == 'communication' && ARGV.include?('--expire') || ARGV[0, 2] == ['uploads', 'remove-session']
        File.open(#{selected_calls.inspect}, 'a') { |file| file.puts JSON.generate('executable' => __FILE__, 'argv' => ARGV) }
      RUBY
      profile = host.send(:profile_link_token)
      native = File.realpath(host.send(:active_codex))
      argv = ['recover-delete', '--source', paths[:source], '--workspace', entry.fetch('name'), '--session', slug, '--operation-id', operation]
      wrong = argv.dup
      wrong[-1] = '9' * 64
      assert_equal(1, host.run('workspace-host', wrong))
      assert(File.exist?(journal))
      metadata_path = File.join(original.fetch('recovery'), 'recovery.json')
      journal_bytes, metadata_bytes = File.binread(journal), File.binread(metadata_path)
      %w[inventory terminal].each do |fault|
        changed = JSON.parse(journal_bytes)
        if fault == 'inventory'
          changed['worktrees_sealed'] = false
        else
          changed['pi'].delete('terminal')
        end
        File.write(journal, JSON.generate(changed))
        File.write(metadata_path, JSON.generate(changed))
        assert_equal(1, host.run('workspace-host', argv.dup), fault)
        assert(File.exist?(f[:authority]), fault)
        File.binwrite(journal, journal_bytes)
        File.binwrite(metadata_path, metadata_bytes)
      end
      wrong_source = File.join(paths[:root], 'wrong-source')
      FileUtils.mkdir_p(wrong_source)
      host.define_singleton_method(:capture!) do |*args|
        return predecessor + "\n" if args[0, 2] == ['nix', 'build'] && args.last == wrong_source
        super(*args)
      end
      wrong = argv.dup
      wrong[wrong.index('--source') + 1] = wrong_source
      assert_equal(1, host.run('workspace-host', wrong))
      host.define_singleton_method(:with_transition_lock) do |mode = File::LOCK_EX, &block|
        File.unlink(@profile)
        File.symlink(candidate, @profile)
        singleton_class.remove_method(:with_transition_lock)
        super(mode, &block)
      end
      assert_equal(1, host.run('workspace-host', argv.dup))
      File.unlink(host.instance_variable_get(:@profile))
      File.symlink(predecessor, host.instance_variable_get(:@profile))
      profile = host.send(:profile_link_token)
      host.instance_variable_get(:@err).truncate(0)
      assert_equal(0, host.run('workspace-host', argv.dup), host.instance_variable_get(:@err).string)
      assert_equal(profile, host.send(:profile_link_token))
      assert_equal(native, File.realpath(host.send(:active_codex)))
      refute(File.exist?(journal))
      refute(File.exist?(f[:authority]))
      completed = JSON.parse(File.read(File.join(original['recovery'], 'recovery.json')))
      assert_equal(original['pi'], completed['pi'])
      assert_equal(operation, completed['operation_id'])
      assert_equal('removed', completed['phase'])
      calls = File.readlines(selected_calls).map { |line| JSON.parse(line) }
      expiry = calls.find { |call| call['argv'].first == 'communication' }
      refute_nil(expiry, 'ordinary communication expiry was skipped')
      assert_equal(File.join(predecessor, 'bin/workspace-portal'), expiry['executable'])
      assert_equal(predecessor, expiry['argv'][expiry['argv'].index('--package-root') + 1])
      assert_includes(expiry['argv'], '--transition-lock-fd')
      assert(calls.any? { |call| call['argv'][0, 2] == ['uploads', 'remove-session'] })
      assert_equal(0, host.run('workspace-host', argv.dup), host.instance_variable_get(:@err).string)
      assert(host.events.any? { |event| event.first == :recovery_claim })
    end
  end

  def test_terminal_pi_delete_moved_tracking_public_replay_with_real_owners
    binary, selected_binary = ENV.values_at('PI_DELETE_RECOVERY_GO_FIXTURE', 'PI_RECOVERY_SELECTED_FIXTURE')
    skip 'owning Go fixture supplies both executables' unless binary && selected_binary
    with_transition_host do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths[:source]]))
      predecessor = File.realpath(host.instance_variable_get(:@profile))
      candidate = make_package(paths[:root], 'pi-moved-tracking-candidate')
      [predecessor, candidate].each do |root|
        File.write(File.join(root, 'share/workspace-portal/runtime-contract.json'), JSON.generate(DevWorkspaceHost::RUNTIME_CONTRACT))
      end
      FileUtils.cp(binary, File.join(candidate, 'bin/workspace-portal'))
      FileUtils.cp(selected_binary, File.join(predecessor, 'bin/workspace-portal'))
      [predecessor, candidate].each { |root| File.chmod(0700, File.join(root, 'bin/workspace-portal')) }
      source = File.expand_path('../../libexec/dev-session', __dir__)
      executor = File.join(candidate, 'libexec/workspace-portal/dev-session')
      FileUtils.mkdir_p(File.dirname(executor))
      File.write(executor, "#!#{RbConfig.ruby}\nload #{source.inspect}\nexit DevSession::CLI.new(ARGV).run\n")
      File.chmod(0700, executor)
      host.candidate = host.executing_package = candidate
      calls = File.join(paths[:root], 'actual-selected-calls.jsonl')
      host.instance_variable_get(:@env).merge!('PI_DELETE_RECOVERY_CLI_CHILD' => '1', 'PI_RECOVERY_SELECTED_CLI_CHILD' => '1', 'PI_RECOVERY_SELECTED_CALLS' => calls)
      host.define_singleton_method(:require_coordination_profile_claim!) { |value| raise 'wrong recovery claim' unless value == candidate }
      entry = host.send(:registry).entries.first
      runtime = host.send(:instance_runtime, entry)
      require_relative '../dev_session/lifecycle_commands_test'
      fixture = Class.new(DevSessionTest) { include PiCreationFixture }.new('fixture')
      f = fixture.send(:pi_lifecycle_fixture, entry.fetch('root'), fork: false,
        state_root: host.instance_variable_get(:@state), authority_dir: runtime.fetch(:authority))
      runner, slug = f.values_at(:runner, :slug)
      operation = '8' * 64
      runner.define_singleton_method(:remove_session_uploads!) { |*| raise DevSession::Error, 'interrupted at tracking_committed' }
      assert_raises(DevSession::Error) { runner.delete(slug, as_is: true, force: true, operation_id: operation) }
      journal = runner.send(:lifecycle_journal_file, slug, 'delete')
      bytes = File.binread(journal)
      original = JSON.parse(bytes)
      assert_equal('tracking_committed', original.fetch('phase'))
      %w[work archive].each { |location| refute(File.exist?(File.join(entry.fetch('root'), location, slug))) }
      manifest = File.join(original.fetch('recovery'), original.fetch('tracking'), 'portal.yml')
      manifest_bytes = File.binread(manifest)
      environment = {'PI_RECOVERY_OWNER_SETUP' => '1', 'PI_RECOVERY_WORKSPACE' => entry.fetch('root'),
        'PI_RECOVERY_STATE' => host.instance_variable_get(:@state), 'PI_RECOVERY_SLUG' => slug}
      stdout, stderr, status = Open3.capture3(environment, selected_binary, '-test.run=^TestPiMovedTrackingSelectedOwnerFixture$', stdin_data: JSON.generate(original.fetch('pi')))
      assert(status.success?, stderr)
      owners = JSON.parse(stdout)
      catalog_bytes = File.binread(owners.fetch('catalog'))
      monitor = owners.fetch('monitor')
      monitor_bytes = File.binread(monitor)
      retained = monitor + '.retained'
      File.rename(monitor, retained)
      argv = ['recover-delete', '--source', paths[:source], '--workspace', entry.fetch('name'), '--session', slug, '--operation-id', operation]
      profile, native = host.send(:profile_link_token), File.realpath(host.send(:active_codex))
      changed = YAML.safe_load(manifest_bytes)
      changed['backend']['session_incarnation'] = 'f' * 64
      File.write(manifest, YAML.dump(changed))
      assert_equal(1, host.run('workspace-host', argv.dup))
      assert_equal(bytes, File.binread(journal))
      assert_equal(catalog_bytes, File.binread(owners.fetch('catalog')))
      File.binwrite(manifest, manifest_bytes)
      File.rename(retained, monitor)
      host.instance_variable_get(:@err).truncate(0)
      assert_equal(1, host.run('workspace-host', argv.dup))
      assert_includes(host.instance_variable_get(:@err).string, 'threadless tracking contradicts retained monitor ownership')
      assert_equal(bytes, File.binread(journal))
      assert_equal(catalog_bytes, File.binread(owners.fetch('catalog')))
      assert_equal(monitor_bytes, File.binread(monitor))
      File.rename(monitor, retained)
      host.instance_variable_get(:@err).truncate(0)
      assert_equal(0, host.run('workspace-host', argv.dup), host.instance_variable_get(:@err).string)
      assert_equal(0, host.run('workspace-host', argv.dup), host.instance_variable_get(:@err).string)
      assert_equal(profile, host.send(:profile_link_token))
      assert_equal(native, File.realpath(host.send(:active_codex)))
      refute(File.exist?(journal))
      completed = JSON.parse(File.read(File.join(original.fetch('recovery'), 'recovery.json')))
      assert_equal(operation, completed.fetch('operation_id'))
      assert_equal(original.fetch('pi'), completed.fetch('pi'))
      assert_equal('removed', completed.fetch('phase'))
      catalog = JSON.parse(File.read(owners.fetch('catalog')))
      assert_empty(catalog.fetch('files'))
      calls = File.readlines(calls).map { |line| JSON.parse(line) }
      %w[require-idle revoke].each { |action| assert(calls.any? { |call| call[0, 2] == ['monitor-lifecycle', action] }) }
      assert_equal(2, calls.count { |call| call[0, 2] == ['uploads', 'remove-session'] })
      f[:audit].each { |path, audit| assert_equal(audit, File.binread(path)) }
    end
  end

  def test_workspace_host_loads_dev_session_only_for_archive_recovery
    script = <<~RUBY
      load ARGV.fetch(0)
      abort 'dev-session loaded eagerly' if defined?(DevSession::Runner)
      begin
        DevWorkspaceHost::Host.allocate.send(:with_verified_archive_recovery, {}, 'example', {}, {}, {})
      rescue KeyError
      end
      abort 'dev-session was not loaded for recovery' unless defined?(DevSession::Runner)
    RUBY
    source = File.expand_path('../../libexec', __dir__)
    Dir.mktmpdir('workspace-host-package-layout') do |root|
      packaged_libexec = File.join(root, 'libexec')
      packaged_session = File.join(packaged_libexec, 'workspace-portal')
      package_contract = File.join(root, 'share', 'workspace-portal')
      FileUtils.mkdir_p([packaged_session, package_contract])
      %w[workspace-host workspace-coordination.rb workspace-machine-identity.rb workspace-coordination-claims.rb workspace-coordination-command.rb workspace-coordination-timing.rb workspace-coordination-host.rb workspace-coordination-claims-host.rb workspace-coordination-execution.rb workspace-coordination-gc.rb workspace-coordination-admission.rb workspace-integration.rb workspace-integration-background.rb workspace-integration-handoff.rb workspace-integration-certification.rb workspace-codex-providers.rb workspace-provider-sessions.rb workspace-provider-bindings.rb workspace-provider-admission.rb workspace-profile-identity.rb workspace-sensitive-sessions.rb workspace-auto-archive.rb workspace-archive-check.rb workspace-archive-cleanup.rb workspace-archive-recovery.rb workspace-tracking-sync.rb workspace-tracking-summaries.rb workspace-source-checkout.rb workspace-cleanup-permissions.rb workspace-session-services.rb workspace-session-backends.rb workspace-session-fork.rb workspace-start-options.rb workspace-maintenance.rb].each do |name|
        FileUtils.cp(File.join(source, name), File.join(packaged_libexec, name))
      end
      public_wrapper = File.join(packaged_session, 'dev-session')
      File.write(public_wrapper, "#!/bin/sh\nexit 0\n")
      wrapped_source = File.join(packaged_session, '.dev-session-wrapped')
      FileUtils.cp(File.join(source, 'dev-session'), wrapped_source)
      %w[workspace-coordination.rb workspace-machine-identity.rb workspace-coordination-claims.rb workspace-coordination-command.rb workspace-coordination-timing.rb workspace-provider-bindings.rb workspace-provider-admission.rb workspace-profile-identity.rb workspace-sensitive-sessions.rb workspace-auto-archive.rb workspace-archive-check.rb workspace-archive-cleanup.rb workspace-archive-recovery.rb workspace-tracking-sync.rb workspace-tracking-summaries.rb workspace-source-checkout.rb workspace-cleanup-permissions.rb workspace-session-services.rb workspace-session-backends.rb workspace-session-fork.rb workspace-start-options.rb].each do |name|
        File.symlink(File.join('..', name), File.join(packaged_session, name))
      end
      FileUtils.cp(File.expand_path('../../portal/internal/session/runtime-contract.json', __dir__),
                   File.join(package_contract, 'runtime-contract.json'))
      {
        source: File.join(source, 'workspace-host'),
        packaged: File.join(packaged_libexec, 'workspace-host')
      }.each do |layout, host_path|
        output, error, status = Open3.capture3(RbConfig.ruby, '-e', script, host_path)
        assert(status.success?, "#{layout}: #{output}#{error}")
      end
      File.unlink(wrapped_source)
      missing_source = <<~RUBY
        load ARGV.fetch(0)
        begin
          DevWorkspaceHost::Host.allocate.send(:with_verified_archive_recovery, {}, 'example', {}, {}, {})
          abort 'missing Ruby source passed'
        rescue DevWorkspaceHost::Error => error
          abort error.message unless error.message.include?('Ruby source is unavailable')
        end
        abort 'public wrapper was loaded as Ruby' if defined?(DevSession::Runner)
      RUBY
      output, error, status = Open3.capture3(RbConfig.ruby, '-e', missing_source,
                                             File.join(packaged_libexec, 'workspace-host'))
      assert(status.success?, "missing wrapped source: #{output}#{error}")
    end
  end

  module RecoveryBehavior
    attr_accessor :recovery_journal, :fail_recovery_preflight, :fail_recovery_executor,
                  :fail_recovery_team, :fail_recovery_verifier,
                  :fail_recovery_final_proof,
                  :selected_recovery_version, :fail_recovery_contract,
                  :change_profile_before_lock

    private

    def codex_version(_command)
      selected_recovery_version || '0.160.0'
    end

    def with_transition_lock(mode = File::LOCK_EX, &block)
      if change_profile_before_lock
        self.change_profile_before_lock = false
        File.unlink(@profile)
        File.symlink(candidate, @profile)
      end
      super(mode, &block)
    end

    def capture_env!(environment, *argv)
      if argv.include?('--retained-only')
        events << [:archive_team, environment, argv]
        raise DevWorkspaceHost::Error, 'injected retained team failure' if fail_recovery_team

        return ''
      end
      return super unless (argv & %w[require-archive-ready require-archived]).any?

      events << [:archive_preflight, environment, argv]
      if fail_recovery_final_proof && events.count { |event| event.first == :archive_preflight } == 2
        raise DevWorkspaceHost::Error, 'injected final archive proof failure'
      end
      raise DevWorkspaceHost::Error, 'injected archive proof failure' if fail_recovery_preflight

      ''
    end

    def with_verified_archive_recovery(_entry, _slug, _journal, _runtime, _environment, selected_version:)
      events << [:archive_tracking_verified, selected_version]
      raise DevWorkspaceHost::Error, 'injected tracking failure' if fail_recovery_verifier

      yield
    end

    def check_codex(command)
      raise DevWorkspaceHost::Error, 'incompatible generated Codex contract' if fail_recovery_contract

      super
    end

    def system_env_interactive!(environment, command, *arguments, pass_fds: [])
      events << [:archive_executor, environment, command, arguments]
      if arguments.include?('--transition-lock-fd')
        fd = arguments.fetch(arguments.index('--transition-lock-fd') + 1)
        raise 'missing borrowed transition descriptor' unless pass_fds.length == 1 && pass_fds.first.fileno.to_s == fd
        File.open(pass_fds.first.path, File::RDWR) do |probe|
          raise 'recovery lost exclusive transition lock' if probe.flock(File::LOCK_SH | File::LOCK_NB)
        end
      else
        raise 'unexpected transition descriptor' unless pass_fds.empty?
      end
      raise DevWorkspaceHost::Error, 'injected lifecycle interruption' if fail_recovery_executor

      File.unlink(recovery_journal)
      sidecar = recovery_journal.sub(/\.archive\.json\z/, '.archive-cleanup.json')
      File.unlink(sidecar) if File.exist?(sidecar)
    end
  end

  def test_recover_archive_uses_selected_executor_and_only_substitutes_protocol_helper
    with_recovery_host do |host, paths|
      creation_before = File.binread(paths.fetch(:creation))
      assert_equal(0, recover_archive(host, paths))
      assert_equal(%i[archive_tracking_verified archive_preflight archive_team archive_preflight archive_executor],
                   host.events.map(&:first).reject { |event| event == :codex_checked })
      preflights = host.events.select { |event| event.first == :archive_preflight }
      assert_equal(%w[team team], preflights.map { |event| event.fetch(2).fetch(1) })
      assert_equal(%w[require-archive-ready require-archived], preflights.map { |event| event.fetch(2).fetch(2) })
      assert_equal('0.160.0', host.events.find { |event| event.first == :archive_tracking_verified }.fetch(1))
      assert(preflights.all? { |event| event.fetch(1).fetch('DEV_WORKSPACE_CODEX_HOME') == paths.fetch(:codex_home) })
      execution = host.events.find { |event| event.first == :archive_executor }
      refute_nil(execution)
      assert_equal(paths.fetch(:candidate), execution.fetch(1).fetch('DEV_WORKSPACES_PROFILE'))
      assert_equal(File.join(paths.fetch(:predecessor), 'libexec/workspace-portal/dev-session'), execution.fetch(2))
      entry = host.send(:registry).find('example-workspace')
      _, expected_command, expected_arguments = host.send(
        :dev_session_invocation, entry, ['archive', paths.fetch(:slug), '--as-is'],
        transition_lock: false, package: paths.fetch(:predecessor)
      )
      assert_equal(expected_command, execution.fetch(2))
      index = expected_arguments.index('--portal-command')
      expected_arguments[index + 1] = File.join(paths.fetch(:candidate), 'bin/workspace-portal')
      assert_equal(expected_arguments, execution.fetch(3))
      assert_equal(paths.fetch(:predecessor), File.realpath(host.instance_variable_get(:@profile)))
      refute(File.exist?(paths.fetch(:journal)))
      assert_equal(creation_before, File.binread(paths.fetch(:creation)))
      refute(host.events.any? { |event| %i[profile_set configured consumers_restarted sessions_quiesced].include?(event.first) })
    end
  end

  def test_recover_archive_accepts_absent_legacy_creation_record
    with_recovery_host(creation_record: false) do |host, paths|
      refute(File.exist?(paths.fetch(:creation)))
      assert_equal(0, recover_archive(host, paths))
      assert(host.events.any? { |event| event.first == :archive_executor })
    end
  end

  def test_recover_removed_modern_archive_uses_candidate_executor_with_selected_generation
    %w[tracking_archived tracking_saved thread_retired runtime_retired archived].each do |phase|
      with_recovery_host do |host, paths|
        journal = JSON.parse(File.read(paths.fetch(:journal)))
        journal['schema'] = 4
        journal['phase'] = phase
        File.write(paths.fetch(:journal), JSON.generate(journal))
        sidecar = paths.fetch(:journal).sub(/\.archive\.json\z/, '.archive-cleanup.json')
        File.write(sidecar, '{}') # Runner owns strict sidecar proof, separately tested.
        executor = File.join(paths.fetch(:candidate), 'libexec/workspace-portal/dev-session')
        FileUtils.mkdir_p(File.dirname(executor))
        File.write(executor, "#!/bin/sh\nexit 0\n")
        File.chmod(0o755, executor)
        token = host.send(:profile_link_token)
        assert_equal(0, recover_archive(host, paths), phase)
        execution = host.events.find { |event| event.first == :archive_executor }
        assert_equal(executor, execution.fetch(2))
        assert_equal(paths.fetch(:candidate), execution.fetch(1).fetch('DEV_WORKSPACES_PROFILE'))
        arguments = execution.fetch(3)
        assert_includes(arguments, '--transition-lock-fd')
        assert_equal(host.instance_variable_get(:@profile), arguments.fetch(arguments.index('--host-profile') + 1))
        assert_equal(paths.fetch(:predecessor), arguments.fetch(arguments.index('--expected-host-generation') + 1))
        assert_equal(File.join(paths.fetch(:candidate), 'bin/workspace-portal'), arguments.fetch(arguments.index('--portal-command') + 1))
        assert_equal(token, host.send(:profile_link_token))
        refute(host.events.any? { |event| %i[archive_preflight archive_team profile_set configured consumers_restarted].include?(event.first) })
        refute(File.exist?(sidecar))
      end
    end
  end

  def test_recover_modern_archive_accepts_only_completed_sidecar_after_journal_removal
    with_recovery_host do |host, paths|
      host.send(:load_archive_recovery_executor!)
      entry = host.send(:registry).find('example-workspace')
      runner = DevSession::Runner.new(workspace: entry.fetch('root'), require_runtime: false)
      cleanup = DevSession::ArchiveCleanup.new(runner, paths.fetch(:slug))
      original = JSON.parse(File.read(paths.fetch(:journal)))
      archive = File.dirname(paths.fetch(:manifest))
      stat = File.stat(archive)
      inventory = {'worktrees' => [], 'containers' => [], 'proofs' => [], 'registered_heads' => {},
                   'tracking_identity' => {'dev' => stat.dev, 'ino' => stat.ino}, 'source_sha256' => 'd' * 64}
      sidecar = original.slice(*DevSession::ArchiveCleanup::BINDING_KEYS).merge(
        'schema' => 3, 'sealed' => true, 'inventory' => inventory,
        'inventory_sha256' => cleanup.send(:inventory_digest, inventory), 'completed' => false
      )
      cleanup.send(:write, sidecar, create: true)
      File.unlink(paths.fetch(:journal))
      assert_equal(1, recover_archive(host, paths))
      refute(host.events.any? { |event| event.first == :archive_executor })
      sidecar['completed'] = true
      cleanup.send(:write, sidecar)
      host.define_singleton_method(:system_env_interactive!) do |environment, command, *arguments, pass_fds: []|
        events << [:archive_executor, environment, command, arguments]
        File.unlink(cleanup.path)
      end
      executor = File.join(paths.fetch(:candidate), 'libexec/workspace-portal/dev-session')
      FileUtils.mkdir_p(File.dirname(executor))
      File.write(executor, "#!/bin/sh\nexit 0\n")
      File.chmod(0o755, executor)
      assert_equal(0, recover_archive(host, paths), host.instance_variable_get(:@err).string)
      assert_equal(executor, host.events.find { |event| event.first == :archive_executor }.fetch(2))
      refute(File.exist?(cleanup.path))
      assert_equal(paths.fetch(:predecessor), File.realpath(host.instance_variable_get(:@profile)))
    end
  end

  def test_recover_archive_checks_the_selected_version_contract_without_a_profile_upgrade
    %w[0.155.0 0.160.0].each do |version|
      with_recovery_host do |host, paths|
        host.selected_recovery_version = version
        selected_codex = File.realpath(host.send(:active_codex))
        token = host.send(:profile_link_token)
        assert_equal(0, recover_archive(host, paths))
        assert_equal(version, host.events.find { |event| event.first == :archive_tracking_verified }.fetch(1))
        assert_equal(selected_codex, File.realpath(host.send(:active_codex)))
        assert_equal(token, host.send(:profile_link_token))
        assert_equal([:codex_checked, selected_codex], host.events.find { |event| event.first == :codex_checked })
      end
    end
  end

  def test_recover_archive_refuses_an_incompatible_generated_selected_contract_before_mutation
    with_recovery_host do |host, paths|
      host.fail_recovery_contract = true
      assert_recovery_refused_before_proof(host, paths, 'generated protocol contract')
      refute(host.events.any? { |event| event.first == :archive_tracking_verified })
      host.fail_recovery_contract = false
      assert_equal(0, recover_archive(host, paths))
    end
  end

  def test_recover_archive_accepts_supported_ready_creation_variants
    %w[managed direct legacy-null-goal].each do |variant|
      with_recovery_host do |host, paths|
        record = JSON.parse(File.read(paths.fetch(:creation)))
        case variant
        when 'managed', 'direct'
          %w[preserve_tracking tracking_origin tracking_plan_sha256 tracking_state_sha256].each do |key|
            record.delete(key)
          end
          record['model'] = 'gpt-6-sol'
          record['effort'] = 'high'
          if variant == 'managed'
            record['schema'] = 2
            record['agent_team_binding'] = "v1.payload.#{'a' * 64}"
            record['agent_team_binding_digest'] = 'a' * 64
          else
            record['schema'] = 3
            record['direct_team'] = {
              'id' => 'delegated', 'name' => 'Full team', 'description' => 'Direct threads',
              'catalogDigest' => 'a' * 64, 'teamDigest' => 'b' * 64,
              'leadModel' => 'gpt-6-sol', 'leadEffort' => 'high',
              'leadInstructions' => "Coordinate the team.\n", 'roles' => %w[lead architect0],
              'members' => [{
                'role' => 'architect', 'address' => 'architect0', 'behavior' => 'designer',
                'purpose' => 'design', 'access' => 'read_only',
                'instructions' => 'Write assigned design artifacts.',
                'model' => 'gpt-6-sol', 'reasoningEffort' => 'xhigh'
              }]
            }
          end
        when 'legacy-null-goal'
          record['goal_sha256'] = nil
          manifest = YAML.safe_load(File.read(paths.fetch(:manifest)))
          manifest.fetch('creation').delete('goal_sha256')
          File.write(paths.fetch(:manifest), YAML.dump(manifest))
        end
        File.write(paths.fetch(:creation), JSON.generate(record))
        creation_before = File.binread(paths.fetch(:creation))
        assert_equal(0, recover_archive(host, paths), variant)
        assert(host.events.any? { |event| event.first == :archive_executor }, variant)
        assert_equal(creation_before, File.binread(paths.fetch(:creation)), variant)
      end
    end
  end

  def test_recover_archive_refuses_unfinished_or_invalid_creation_before_proof
    %w[creating malformed wrong-slug unsafe-mode goal-mismatch invalid-tracking unknown-schema
       unknown-state oversized symlink nonregular explicit-null-goal].each do |failure|
      with_recovery_host do |host, paths|
        creation = paths.fetch(:creation)
        case failure
        when 'creating'
          record = JSON.parse(File.read(creation))
          record['state'] = 'creating'
          record['tmux_identity'] = 'f' * 64
          File.write(creation, JSON.generate(record))
        when 'malformed'
          File.write(creation, '{')
        when 'wrong-slug', 'invalid-tracking', 'unknown-schema', 'unknown-state'
          record = JSON.parse(File.read(creation))
          case failure
          when 'wrong-slug'
            record['slug'] = 'wrong'
          when 'invalid-tracking'
            record['tracking_plan_sha256'] = 'wrong'
          when 'unknown-schema'
            record['schema'] = 99
          when 'unknown-state'
            record['state'] = 'unknown'
          end
          File.write(creation, JSON.generate(record))
        when 'unsafe-mode'
          File.chmod(0o644, creation)
        when 'goal-mismatch'
          manifest = YAML.safe_load(File.read(paths.fetch(:manifest)))
          manifest.fetch('creation')['goal_sha256'] = 'f' * 64
          File.write(paths.fetch(:manifest), YAML.dump(manifest))
        when 'oversized'
          File.write(creation, JSON.generate(JSON.parse(File.read(creation)).merge('padding' => 'x' * 65_536)))
        when 'symlink'
          File.rename(creation, "#{creation}.target")
          File.symlink("#{creation}.target", creation)
        when 'nonregular'
          File.unlink(creation)
          Dir.mkdir(creation)
        when 'explicit-null-goal'
          record = JSON.parse(File.read(creation))
          record['goal_sha256'] = nil
          File.write(creation, JSON.generate(record))
          manifest = YAML.safe_load(File.read(paths.fetch(:manifest)))
          manifest.fetch('creation')['goal_sha256'] = nil
          File.write(paths.fetch(:manifest), YAML.dump(manifest))
        end
        assert_recovery_refused_before_proof(host, paths, failure)
      end
    end
  end

  def test_recover_archive_refuses_competing_operations_with_ready_creation
    %w[start fork agent-teams-migration removal revive].each do |name|
      with_recovery_host do |host, paths|
        conflict = File.join(File.dirname(paths.fetch(:journal)), "#{paths.fetch(:slug)}.#{name}.json")
        File.write(conflict, '{}')
        assert_recovery_refused_before_proof(host, paths, name)
      end
    end
  end

  def test_recover_archive_refuses_a_cleanup_sidecar_before_selected_executor_proof
    with_recovery_host do |host, paths|
      sidecar = File.join(File.dirname(paths.fetch(:journal)), "#{paths.fetch(:slug)}.archive-cleanup.json")
      File.write(sidecar, '{}')
      assert_recovery_refused_before_proof(host, paths, 'cleanup sidecar')
      assert_equal('{}', File.binread(sidecar))
    end
  end

  def test_recover_archive_refuses_wrong_source_phase_identity_and_missing_journal
    %w[source phase workspace root missing conflict contract generation].each do |failure|
      with_recovery_host do |host, paths|
        case failure
        when 'source'
          host.executing_package = paths.fetch(:predecessor)
        when 'phase', 'workspace'
          journal = JSON.parse(File.read(paths.fetch(:journal)))
          journal[failure == 'phase' ? 'phase' : 'workspace'] = 'wrong'
          File.write(paths.fetch(:journal), JSON.generate(journal))
        when 'root'
          manifest = YAML.safe_load(File.read(paths.fetch(:manifest)))
          manifest.fetch('codex')['thread_id'] = 'other'
          File.write(paths.fetch(:manifest), YAML.dump(manifest))
        when 'missing'
          File.unlink(paths.fetch(:journal))
        when 'conflict'
          File.write(File.join(File.dirname(paths.fetch(:journal)), "#{paths.fetch(:slug)}.removal.json"), "{}")
        when 'contract'
          contract = File.join(paths.fetch(:predecessor), 'share/workspace-portal/runtime-contract.json')
          data = JSON.parse(File.read(contract))
          data.delete('devSessionFlags')
          File.write(contract, JSON.generate(data))
        when 'generation'
          host.change_profile_before_lock = true
        end
        assert_equal(1, recover_archive(host, paths), failure)
        refute(host.events.any? { |event| event.first == :archive_executor }, failure)
        assert_equal(paths.fetch(:predecessor), File.realpath(host.instance_variable_get(:@profile))) unless failure == 'generation'
      end
    end
  end

  def test_recover_archive_keeps_journal_on_failed_proof_or_executor_and_retries
    with_recovery_host do |host, paths|
      host.fail_recovery_preflight = true
      assert_equal(1, recover_archive(host, paths))
      assert(File.file?(paths.fetch(:journal)))
      refute(host.events.any? { |event| event.first == :archive_executor })
      host.fail_recovery_preflight = false
      host.fail_recovery_executor = true
      assert_equal(1, recover_archive(host, paths))
      assert(File.file?(paths.fetch(:journal)))
      host.fail_recovery_executor = false
      assert_equal(0, recover_archive(host, paths))
      refute(File.exist?(paths.fetch(:journal)))
      assert_equal(1, recover_archive(host, paths))
    end
  end

  def test_recover_archive_keeps_journal_when_verifier_or_team_fails
    with_recovery_host do |host, paths|
      %i[fail_recovery_verifier fail_recovery_team].each do |failure|
        host.public_send("#{failure}=", true)
        host.events.clear
        assert_equal(1, recover_archive(host, paths), failure)
        assert(File.file?(paths.fetch(:journal)), failure)
        assert_equal(paths.fetch(:predecessor), File.realpath(host.instance_variable_get(:@profile)), failure)
        refute(host.events.any? { |event| event.first == :archive_executor }, failure)
        host.public_send("#{failure}=", false)
      end
      host.events.clear
      assert_equal(0, recover_archive(host, paths))
    end
  end

  def test_recover_archive_final_team_proof_blocks_executor
    with_recovery_host do |host, paths|
      host.fail_recovery_final_proof = true
      assert_equal(1, recover_archive(host, paths))
      assert_equal(%i[archive_tracking_verified archive_preflight archive_team archive_preflight],
                   host.events.map(&:first).reject { |event| event == :codex_checked })
      assert(File.file?(paths.fetch(:journal)))
      assert_equal(paths.fetch(:predecessor), File.realpath(host.instance_variable_get(:@profile)))
      host.fail_recovery_final_proof = false
      host.events.clear
      assert_equal(0, recover_archive(host, paths))
    end
  end

  def test_recover_archive_preserves_existing_abandoned_mode_without_force
    with_recovery_host do |host, paths|
      journal = JSON.parse(File.read(paths.fetch(:journal)))
      journal['mode'] = 'abandoned'
      File.write(paths.fetch(:journal), JSON.generate(journal))
      assert_equal(0, recover_archive(host, paths))
      arguments = host.events.find { |event| event.first == :archive_executor }.fetch(3)
      assert_equal(%w[archive 2026-09-29-recover-example --as-is --abandoned],
                   arguments[(arguments.index('--') + 1)..])
      refute_includes(arguments, '--force')
      refute_includes(arguments, '--portal-authorized')
    end
  end

  def test_normal_switch_still_refuses_journal_then_succeeds_after_recovery
    with_recovery_host do |host, paths|
      host.executing_package = nil
      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      host.executing_package = paths.fetch(:candidate)
      assert_equal(0, recover_archive(host, paths), host.instance_variable_get(:@err).string)
      host.executing_package = nil
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]), host.instance_variable_get(:@err).string)
      assert_equal(paths.fetch(:candidate), File.realpath(host.instance_variable_get(:@profile)))
    end
  end

  def test_archive_recovery_projects_only_optional_held_capability
    [:absent, 1, 0, 2, '1', 1.0, true].each do |value|
      with_recovery_host do |host, paths|
        path = File.join(paths.fetch(:predecessor), 'share/workspace-portal/runtime-contract.json')
        contract = JSON.parse(File.read(path))
        value == :absent ? contract.delete('maintenanceHeldCompletionPolicy') : contract['maintenanceHeldCompletionPolicy'] = value
        File.write(path, JSON.generate(contract))
        if value == :absent || value.is_a?(Integer) && value == 1
          assert_equal(0, recover_archive(host, paths), host.instance_variable_get(:@err).string)
        else
          assert_recovery_refused_before_proof(host, paths, value)
        end
      end
    end
  end

  def test_archive_recovery_rejects_wrong_additive_or_original_predecessor_contract
    [['maintenanceMcpPolicy', 2], ['maintenanceMcpPolicy', 1.0], ['maintenancePolicy', true], ['maintenanceStateSchema', 0], ['workspaceReportingPolicy', 99]].each do |key, value|
      with_recovery_host do |host, paths|
        path = File.join(paths.fetch(:predecessor), 'share/workspace-portal/runtime-contract.json')
        data = JSON.parse(File.read(path)); data[key] = value
        File.write(path, JSON.generate(data))
        assert_recovery_refused_before_proof(host, paths, key)
      end
    end
  end

  private

  def assert_recovery_refused_before_proof(host, paths, failure)
    journal_before = File.binread(paths.fetch(:journal))
    assert_equal(1, recover_archive(host, paths), failure)
    refute(host.events.any? { |event| %i[archive_preflight archive_team archive_executor].include?(event.first) }, failure)
    assert_equal(journal_before, File.binread(paths.fetch(:journal)), failure)
    assert_equal(paths.fetch(:predecessor), File.realpath(host.instance_variable_get(:@profile)), failure)
  end

  def recover_archive(host, paths)
    host.run('workspace-host', [
      'recover-archive', '--source', paths.fetch(:source),
      '--workspace', 'example-workspace', '--session', paths.fetch(:slug)
    ])
  end

  def with_recovery_host(creation_record: true)
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      predecessor = File.realpath(host.instance_variable_get(:@profile))
      candidate = make_package(paths.fetch(:root), 'package-two')
      [predecessor, candidate].each do |package|
        File.write(File.join(package, 'share/workspace-portal/runtime-contract.json'),
                   JSON.generate(package == predecessor ? DevWorkspaceHost::RUNTIME_CONTRACT.reject { |key, _| key.start_with?('maintenance') } : DevWorkspaceHost::RUNTIME_CONTRACT))
        helper = File.join(package, 'bin/workspace-portal')
        File.write(helper, <<~SH)
          #!/bin/sh
          if [ "$1 $2" = "snajpagent-runtime retained-inventory" ]; then
            printf '%s\n' '{"version":1,"disposition":"absent","phases":[]}'
          fi
          exit 0
        SH
        File.chmod(0o755, helper)
      end
      executor = File.join(predecessor, 'libexec/workspace-portal/dev-session')
      FileUtils.mkdir_p(File.dirname(executor))
      File.write(executor, "#!/bin/sh\nexit 0\n")
      File.chmod(0o755, executor)
      codex_home = File.join(paths.fetch(:root), 'state/codex-homes/example-workspace')
      FileUtils.mkdir_p(codex_home)
      host.candidate = candidate
      host.executing_package = candidate
      host.extend(RecoveryBehavior)
      host.define_singleton_method(:registration_plan_for) do |entry, package: package_root|
        plan = super(entry, package:)
        if send(:reporting_startup_contract?, package)
          contract = JSON.parse(File.read(File.join(package, 'share/workspace-portal/runtime-contract.json')))
          tools = %w[report_to_lead session_communication monitor_operation]
          tools << 'maintain_goal' if contract['codexAutomaticGoals'] == 1
          tools << 'session_tasks' if contract['sessionTasks'] == 1
          values = {'command' => File.join(package, 'bin/workspace-portal'),
            'args' => ['team-mcp', '--user-state-root', @state, '--workspace', entry.fetch('root'), '--host-profile', @profile],
            'required' => true, 'enabled_tools' => tools,
            'tools.report_to_lead.approval_mode' => 'approve', 'tools.session_communication.approval_mode' => 'approve',
            'tools.monitor_operation.approval_mode' => 'approve'}
          values['tools.maintain_goal.approval_mode'] = 'approve' if tools.include?('maintain_goal')
          values['tools.session_tasks.approval_mode'] = 'approve' if tools.include?('session_tasks')
          plan.argv = values.flat_map { |key, value| ['-c', "mcp_servers.team_reporting.#{key}=#{JSON.generate(value)}"] }
        end
        plan
      end
      host.events.clear
      entry = host.send(:registry).find('example-workspace')
      slug = '2026-09-29-recover-example'
      root_thread = '11111111-1111-7111-8111-111111111111'
      locks = File.join(entry.fetch('root'), 'worktrees', '.locks')
      FileUtils.mkdir_p(locks)
      journal = File.join(locks, "#{slug}.archive.json")
      File.write(journal, JSON.generate(
        'schema' => 2, 'slug' => slug, 'workspace' => entry.fetch('root'),
        'operation_id' => 'a' * 64, 'phase' => 'tracking_committed',
        'mode' => 'complete', 'proven_heads' => {}, 'finalized_at' => '2026-09-29T10:00:00Z',
        'retained_thread_id' => root_thread, 'target_tracking_sha256' => 'b' * 64
      ))
      File.chmod(0o600, journal)
      archive = File.join(entry.fetch('root'), 'archive', slug)
      FileUtils.mkdir_p(archive)
      manifest = File.join(archive, 'portal.yml')
      File.write(manifest, YAML.dump(
        'slug' => slug, 'codex' => { 'thread_id' => root_thread,
                                    'socket_path' => host.send(:instance_runtime, entry).fetch(:codex) },
        'creation' => { 'state' => 'ready', 'goal_sha256' => 'c' * 64 }
      ))
      creation = File.join(locks, "#{slug}.creation.json")
      if creation_record
        File.write(creation, JSON.generate(
          'schema' => 1, 'slug' => slug, 'goal_sha256' => 'c' * 64,
          'run_codex' => true, 'state' => 'ready', 'preserve_tracking' => true,
          'tracking_origin' => 'retained', 'tracking_plan_sha256' => 'd' * 64,
          'tracking_state_sha256' => 'e' * 64
        ))
        File.chmod(0o600, creation)
      end
      host.recovery_journal = journal
      yield host, paths.merge(predecessor:, candidate:, codex_home:, journal:, manifest:, creation:, slug:)
    end
  end
end

class WorkspaceHostTest < Minitest::Test
  def test_archive_recovery_maintenance_pairs
    [[1, 1, true], [2, 2, true], [1, 2, false], [2, nil, false], [3, 3, false], [1.0, 1, false]].each do |schema, policy, supported|
      with_recovery_host do |host, paths|
        path = File.join(paths.fetch(:predecessor), 'share/workspace-portal/runtime-contract.json')
        contract = JSON.parse(File.read(path))
        contract['maintenanceStateSchema'] = schema
        policy.nil? ? contract.delete('maintenancePolicy') : contract['maintenancePolicy'] = policy
        contract['maintenanceMcpPolicy'] = 1 if schema == 1
        File.write(path, JSON.generate(contract))
        token = host.send(:profile_link_token)
        assert_equal(supported ? 0 : 1, recover_archive(host, paths), [schema, policy].inspect)
        assert_equal(token, host.send(:profile_link_token))
      end
    end
  end

end
