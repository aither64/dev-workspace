# frozen_string_literal: true

require_relative 'suspension_test'
require_relative '../support/live_switch_policy_one'
require_relative '../support/live_switch_policy_two'

class WorkspaceHostTest < Minitest::Test
  def test_automatic_goal_creation_receipt_survives_profile_preparation_without_effects
    with_reporting_transition_host do |host, paths|
      entry = host.send(:registry).entries.first
      workspace = entry.fetch('root')
      slug = '2026-12-11-goal-preference'
      receipt = direct_portal_creation_receipt(
        managed_portal_creation_receipt(workspace, slug, 'c' * 64, state: 'ready'))
      receipt.fetch('request')['automaticGoals'] = true
      creations = File.join(host.instance_variable_get(:@state), 'portal',
        "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}", 'creations')
      FileUtils.mkdir_p(creations, mode: 0o700)
      path = File.join(creations, "#{slug}.json")
      bytes = JSON.generate(receipt)
      File.write(path, bytes, mode: 'w', perm: 0o600)
      assert_nil host.send(:profile_link_token)

      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])

      assert_equal host.candidate, prepared.fetch('candidatePackage')
      assert_nil host.send(:profile_link_token)
      assert_equal bytes, File.binread(path)
      refute File.exist?(File.join(workspace, 'worktrees', '.locks', "#{slug}.creation.json"))
      refute host.events.any? { |event| %i[profile_set configured sessions_quiesced consumers_restarted].include?(event.first) }
      receipt['state'] = 'running'
      File.write(path, JSON.generate(receipt))
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:prepare_profile, ['--source', paths.fetch(:source)]) }
      assert_includes error.message, 'unfinished session operations'
      assert_nil host.send(:profile_link_token)
    end
  end

  def test_reporting_reader_bridge_preserves_policy_three_launch
    with_reporting_transition_host(reporting_policy: 3) do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      entry = host.send(:registry).entries.first
      marker = host.send(:load_registration_marker, entry)
      native = File.realpath(host.send(:active_codex))
      host.candidate = File.join(paths.fetch(:root), 'package-two')
      host.busy = ['active lead and member']
      host.events.clear
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]), host.instance_variable_get(:@err).string)
      assert_equal(host.candidate, File.realpath(host.instance_variable_get(:@profile)))
      assert_equal(marker, host.send(:load_registration_marker, entry))
      assert_equal(native, File.realpath(host.send(:active_codex)))
      refute_equal(host.candidate, marker.dig('launch', 'package_root'))
      refute(host.events.any? { |event| %i[sessions_quiesced consumers_restarted].include?(event.first) || event.last.to_s.start_with?('workspace-maintenance@') })
      assert_nil(host.send(:pending_codex_update))
    end
  end

  def test_control_repair_public_switch_and_activate_preserve_complete_launch
    with_reporting_transition_host(reporting_policy: 3) do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      entry = host.send(:registry).entries.first
      marker_path = host.send(:registration_marker_path, entry)
      native = File.realpath(host.send(:active_codex))
      old = host.candidate
      host.candidate = File.join(paths.fetch(:root), 'package-two')
      host.busy = ['active bound lead, member and owned child']
      # The selected source and repair declare current readers, while the actual
      # retained helper was started by an older package. Its launch stays intact.
      retained_helper = make_package(paths.fetch(:root), 'retained-helper')
      [[old, 4], [host.candidate, 4], [retained_helper, 3]].each do |package, reader|
        contract = DevWorkspaceHost::RUNTIME_CONTRACT.merge('workspaceReportingPolicy' => 3,
          'codexProviderBindingStateSchema' => reader, 'codexRuntimeAuthoritySchema' => reader)
        # This retained reporting-policy-3 package predates automatic goals.
        contract.delete('codexAutomaticGoals')
        File.write(File.join(package, 'share/workspace-portal/runtime-contract.json'), JSON.generate(contract))
      end
      host.send(:write_registration_marker, entry, native, host.send(:registration_plan_for, entry, package: retained_helper))
      launch = File.binread(marker_path)
      host.define_singleton_method(:provider_catalog) do
        {'digest' => 'a' * 64, 'catalog' => {'schema' => 1, 'initialProvider' => 'openai',
          'providers' => [{'id' => 'openai', 'label' => 'Source', 'kind' => 'subscription'}]}}
      end
      state_path = host.send(:provider_state_path, entry)
      FileUtils.mkdir_p(File.dirname(state_path), mode: 0700)
      File.write(state_path, JSON.generate('schema' => 1, 'workspace' => entry.fetch('name'), 'root' => entry.fetch('root'), 'socket' => host.send(:instance_runtime, entry).fetch(:codex), 'active' => 'openai', 'receipts' => {}), mode: 'w', perm: 0600)
      state = File.binread(state_path)
      configure = DevWorkspaceHost::Host.instance_method(:configure_user_services)
      host.define_singleton_method(:configure_user_services) { |**options| configure.bind_call(self, **options) }
      activate = DevWorkspaceHost::Host.instance_method(:activate_installed)
      host.define_singleton_method(:activate_installed) { |command| activate.bind_call(self, command) }
      activated = []
      host.define_singleton_method(:system_env!) do |environment, command, *argv, pass_fds:|
        raise 'transition lock was not transferred' unless pass_fds.map { |fd| fd.fileno.to_s } == [environment.fetch('DEV_WORKSPACE_TRANSITION_LOCK_FD')]
        raise 'unexpected target entry' unless command == File.join(candidate, 'bin/workspace-host') && argv == ['_activate']
        previous = @env
        @env = environment
        activated << candidate
        send(:activate, [])
      ensure
        @env = previous
      end
      plans = host.send(:registration_plans, package: host.candidate)
      refute(host.send(:codex_restart_required?, plans, native, package: host.candidate, predecessor: old))
      host.events.clear
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]), host.instance_variable_get(:@err).string)
      assert_equal([host.candidate], activated)
      assert_equal(host.candidate, File.realpath(host.instance_variable_get(:@profile)))
      assert_equal(native, File.realpath(host.send(:active_codex)))
      assert_equal(launch, File.binread(marker_path), 'actual launch tuple must remain byte-identical')
      assert_equal(state, File.binread(state_path), 'provider request/recovery state changed')
      commands = host.events.filter_map { |event| event.drop(1) if event.first == :command }
      assert_includes(commands, ['systemctl', '--user', 'try-restart', host.send(:provider_worker_unit, entry)])
      assert(commands.any? { |command| command.include?('try-restart') && command.include?('workspace-portal@example-workspace.service') })
      refute(host.events.any? { |event| %i[sessions_quiesced consumers_restarted].include?(event.first) || event.last.to_s.start_with?('workspace-maintenance@') })
      assert_nil(host.send(:pending_codex_update))
    end
  end

  def test_storage_restart_authority
    %w[exact missing wrong absent malformed].each do |storage|
      Dir.mktmpdir do |directory|
        package, entry, host = registration_host(directory)
        plan = host.send(:registration_plan_for, entry, package:)
        codex = File.realpath(host.send(:active_codex))
        host.send(:write_registration_marker, entry, codex, plan)
        path = host.send(:registration_marker_path, entry)
        marker = JSON.parse(File.read(path))
        if storage == 'missing'
          marker.fetch('launch').delete('storage')
        elsif storage == 'wrong'
          marker.fetch('launch').fetch('storage')['home'] = File.join(directory, 'private-storage-canary')
        end
        if storage == 'absent'
          File.unlink(path)
        else
          File.write(path, storage == 'malformed' ? '{' : JSON.generate(marker))
        end

        restart = host.send(:codex_restart_required?, [[entry, plan]], codex,
                            package:, predecessor: package, active: codex)
        assert_equal(storage != 'exact', restart, storage)
        assert_equal(:malformed, host.send(:load_registration_marker, entry)) if storage == 'wrong'
      end
    end
  end

  def test_shared_home_marker_requires_native_restart
    Dir.mktmpdir do |directory|
      package, entry, host = registration_host(directory)
      plan = host.send(:registration_plan_for, entry, package:)
      codex = File.realpath(host.send(:active_codex))
      marker = host.send(:registration_marker, entry, codex, plan)
      assert(host.send(:marker_has_semantics?, marker, codex, plan))
      marker.fetch('launch').delete('storage')
      decoded = host.send(:decode_registration_marker, JSON.generate(marker), entry)
      assert_kind_of(Hash, decoded)
      refute(host.send(:marker_has_semantics?, decoded, codex, plan))
    end
  end

  def test_claim_profile_switch_keeps_ownership_and_recovers_forward
    with_ready_coordination_session do |host, entry, slug, _path, _journal, _manifest_path, _engine|
      predecessor = host.candidate
      paths_root = File.dirname(predecessor)
      host.candidate = make_package(paths_root, 'claim-candidate')
      catalog = {'schema' => 1, 'repositories' => {'configuration' => {'remote' => 'git@github.com:example/configuration.git'}},
        'profileMachine' => 'example:host', 'adapters' => {'fixture' => {'protocol' => 1, 'command' => RbConfig.ruby}},
        'machines' => {'host' => {'id' => 'example:host', 'aliases' => [], 'adapter' => 'fixture', 'configurationRepository' => 'configuration', 'selector' => 'host'}}}
      [predecessor, host.candidate].each do |package|
        share = File.join(package, 'share/dev-workspace')
        File.write(File.join(share, 'coordination.json'), JSON.generate(catalog))
        File.write(File.join(share, 'coordination-contract.json'), JSON.generate(WorkspaceCoordination::CONTRACT))
        File.write(File.join(share, 'claim-contract.json'), JSON.generate(WorkspaceCoordination::CLAIM_CONTRACT))
      end
      policy = {'schema' => 1, 'profileTarget' => {'kind' => 'repository', 'origin' => 'github.com/example/configuration', 'name' => 'host'},
        'legacyAliases' => [{'resource' => 'machine:example:host', 'identity' => {'kind' => 'repository', 'origin' => 'github.com/example/configuration', 'name' => 'host'}}]}
      File.write(File.join(host.candidate, 'share/dev-workspace/machine-identity-policy.json'), JSON.generate(policy))
      host.instance_variable_set(:@coordination_catalog, WorkspaceCoordination::Catalog.new(predecessor))
      host.instance_variable_set(:@coordination_machine_policy, nil)
      host.instance_variable_set(:@coordination_store, nil)
      host.define_singleton_method(:coordination_engine) do |selected|
        runtime = instance_runtime(selected)
        WorkspaceCoordination::Engine.new(state: @state, package: package_root, profile: @profile,
          workspace: selected['root'], entry: selected.merge('socket' => runtime[:codex], 'portalUrl' => 'https://workspace.example.test'), env: @env.to_h, fixtures: true)
      end
      engine = host.send(:coordination_engine, entry)
      person = engine.claim_owner(slug)
      operation = engine.acquire_claim(person, {'schema' => 1, 'requestId' => SecureRandom.uuid,
        'repositories' => [], 'machines' => ['host'], 'label' => 'profile fixture'})
      env = host.instance_variable_get(:@env)
      source = File.join(paths_root, 'source')
      assert_equal 1, host.run('workspace-host', ['switch', '--source', source]), host.instance_variable_get(:@err).string
      assert_empty engine.store.read['jobs']
      env.merge!('DEV_WORKSPACE_CLAIM_ID' => operation['id'], 'DEV_WORKSPACE_NAME' => entry['name'],
        'DEV_SESSION_SLUG' => 'wrong-session', 'DEV_SESSION_WORKSPACE' => entry['root'])
      source = File.join(paths_root, 'source')
      assert_equal 4, host.run('workspace-host', ['switch', '--source', source])
      assert_equal predecessor, File.realpath(host.instance_variable_get(:@profile))
      env['DEV_SESSION_SLUG'] = slug
      host.fail_activation = true
      assert_equal 1, host.run('workspace-host', ['switch', '--source', source])
      assert_equal host.candidate, File.realpath(host.instance_variable_get(:@profile))
      refute_nil host.send(:pending_codex_update)
      assert_equal 'held', engine.store.claims['claims'][operation['id']]['state']
      assert_equal 0, host.run('workspace-host', ['switch', '--source', source]), host.instance_variable_get(:@err).string
      assert_nil host.send(:pending_codex_update)
      assert_equal host.candidate, File.realpath(host.instance_variable_get(:@profile))
      waiting = engine.acquire_claim(person, {'schema' => 1, 'requestId' => SecureRandom.uuid,
        'repositories' => [], 'machines' => ['host'], 'label' => 'wait during suspension'})
      assert_equal 'waiting', waiting['state']
      assert_equal 0, host.run('workspace-host', ['suspend'])
      assert engine.store.read['suspended']
      assert_raises(WorkspaceCoordination::Error) { engine.tick_claims(person) }
      assert_equal 'waiting', engine.store.claims['claims'][waiting['id']]['state']
      assert_equal 'held', engine.store.claims['claims'][operation['id']]['state']
      assert_equal 0, host.run('workspace-host', ['resume']), host.instance_variable_get(:@err).string
      refute engine.store.read['suspended']
      assert_equal 'held', engine.store.claims['claims'][operation['id']]['state']
      assert_equal 'released', engine.change_claim(person, operation['id'], 'release')['state']
      engine.tick_claims(person)
      assert_equal 'held', engine.store.claims['claims'][waiting['id']]['state']
      engine.change_claim(person, waiting['id'], 'release')
      assert_empty engine.store.held_claim_resources
    end
  end

  def with_reporting_transition_host(reporting_policy: 1, live_switch_policy: DevWorkspaceHost::RUNTIME_CONTRACT.fetch('livePackageSwitchPolicy'))
    with_transition_host do |host, paths|
      [host.candidate, make_package(paths.fetch(:root), 'package-two')].each do |package|
        contract = File.join(package, 'share/workspace-portal/runtime-contract.json')
        File.write(contract, JSON.generate(JSON.parse(File.read(contract)).merge('workspaceReportingPolicy' => reporting_policy,
          'livePackageSwitchPolicy' => live_switch_policy)))
      end
      host.define_singleton_method(:registration_plan_for) do |entry, package: package_root|
        contract = JSON.parse(File.read(File.join(package, 'share/workspace-portal/runtime-contract.json')))
        policy = contract.fetch('workspaceReportingPolicy')
        tools = ['report_to_lead']
        tools << 'session_communication' if policy >= 2
        tools << 'monitor_operation' if [3, 4].include?(policy)
        tools << 'maintain_goal' if contract['codexAutomaticGoals'] == 1
        values = [
          ['command', File.join(package, 'bin/workspace-portal')],
          ['args', ['team-mcp', '--user-state-root', @state, '--workspace', entry.fetch('root'), '--host-profile', @profile]],
          ['required', true], ['enabled_tools', tools], ['tools.report_to_lead.approval_mode', 'approve']
        ]
        values << ['tools.session_communication.approval_mode', 'approve'] if policy >= 2
        values << ['tools.monitor_operation.approval_mode', 'approve'] if [3, 4].include?(policy)
        values << ['tools.maintain_goal.approval_mode', 'approve'] if tools.include?('maintain_goal')
        argv = values.flat_map { |key, value| ['-c', "mcp_servers.team_reporting.#{key}=#{JSON.generate(value)}"] }
        DevWorkspaceHost::RegistrationPlan.new(package_root: package, argv:, digest: 'a' * 64,
          policy: 1, required_native_child_threads: 0, states: [])
      end
      yield host, paths
    end
  end

  def test_observer_policy_cutover_from_frozen_source_refreshes_target_and_recovers_forward
    with_reporting_transition_host(reporting_policy: 3, live_switch_policy: 2) do |host, paths|
      source = host.candidate
      contract = File.join(source, 'share/workspace-portal/runtime-contract.json')
      File.write(contract, JSON.generate(JSON.parse(File.read(contract)).merge('livePackageSwitchPolicy' => 1)))
      host.extend(DevWorkspaceHost::LiveSwitchPolicyOne)
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      entry = host.send(:registry).entries.first
      old_marker = host.send(:load_registration_marker, entry)
      codex = File.realpath(host.send(:active_codex))
      host.candidate = File.join(paths.fetch(:root), 'package-two')
      plan = host.send(:registration_plan_for, entry, package: host.candidate)
      assert(host.send(:valid_reporting_registration_argv?, plan.argv, entry, host.candidate))
      assert(host.send(:marker_has_semantics?, old_marker, codex, plan), 'native/policy3 argv must stay equivalent')
      assert(host.send(:live_package_switch_contract?, source), 'source fixture must execute frozen policy1')
      refute(host.send(:live_package_switch_contract?, host.candidate), 'policy2 selects restart, not live preservation')
      assert(host.send(:codex_restart_required?, [[entry, plan]], codex, package: host.candidate, predecessor: source))

      ['active native turn', 'unknown native execution proof'].each do |reason|
        host.busy = [reason]
        host.events.clear
        assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
        assert_equal(source, File.realpath(host.instance_variable_get(:@profile)))
        assert_equal(old_marker, host.send(:load_registration_marker, entry))
        refute(host.events.any? { |event| event.first == :profile_set })
      end
      host.busy = []
      # Execute the real target _activate entry. Only external service/profile
      # effects stay in TransitionHost; the target uses its compiled policy2.
      host.extend(DevWorkspaceHost::LiveSwitchPolicyTwo)
      target_predicate = host.method(:live_package_switch_contract?)
      host.define_singleton_method(:live_package_switch_contract?, DevWorkspaceHost::LiveSwitchPolicyOne.instance_method(:live_package_switch_contract?))
      host.define_singleton_method(:activate_installed) do |command|
        source_predicate = method(:live_package_switch_contract?)
        define_singleton_method(:live_package_switch_contract?, target_predicate)
        DevWorkspaceHost::Host.instance_method(:activate_installed).bind(self).call(command)
      ensure
        define_singleton_method(:live_package_switch_contract?, source_predicate)
      end
      host.define_singleton_method(:system_env!) do |environment, _command, *argv|
        raise 'unexpected target entry' unless argv == ['_activate']
        previous = @env
        @env = environment
        send(:activate, [])
      ensure
        @env = previous
      end
      host.fail_restart = true
      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(host.candidate, File.realpath(host.instance_variable_get(:@profile)))
      pending = host.send(:pending_codex_update)
      assert_equal(host.candidate, pending.fetch('package_root'))
      assert_equal(old_marker, host.send(:load_registration_marker, entry), 'failed restart must not relabel old launch')
      # The stable retry now executes target2 and keeps the same forward target.
      host.define_singleton_method(:live_package_switch_contract?, target_predicate)
      host.fail_restart = false
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]), host.instance_variable_get(:@err).string)
      marker = host.send(:load_registration_marker, entry)
      assert_equal(host.candidate, marker.dig('launch', 'package_root'))
      assert_equal(codex, marker.dig('launch', 'codex_path'))
      assert_nil(host.send(:pending_codex_update))
      assert_equal('mcp_servers.team_reporting.enabled_tools=["report_to_lead","session_communication","monitor_operation"]', plan.argv[7])
      host.candidate = make_package(paths.fetch(:root), 'policy-two-followup')
      path = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      File.write(path, JSON.generate(JSON.parse(File.read(path)).merge('workspaceReportingPolicy' => 3, 'livePackageSwitchPolicy' => 2)))
      host.busy = ['active lead']
      host.events.clear
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(marker, host.send(:load_registration_marker, entry), '2-to-2 live update retains actual launch')
      refute(host.events.any? { |event| %i[sessions_quiesced consumers_restarted].include?(event.first) })
    end
  end

  def test_reporting_package_update_preserves_active_codex_and_actual_launch_marker
    with_reporting_transition_host(reporting_policy: 4) do |host, paths|
      assert_equal 0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)])
      entry = host.send(:registry).entries.first
      marker = host.send(:load_registration_marker, entry)
      original_package = host.candidate
      host.candidate = File.join(paths.fetch(:root), 'package-two')
      plan = host.send(:registration_plan_for, entry, package: host.candidate)
      refute_equal marker.dig('launch', 'argv'), plan.argv
      host.busy = ['active lead and member']
      host.events.clear

      assert_equal 0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]), host.instance_variable_get(:@err).string
      assert_equal host.candidate, File.realpath(host.instance_variable_get(:@profile))
      refute host.events.any? { |event| %i[sessions_quiesced sessions_restored consumers_restarted].include?(event.first) }
      assert_equal marker, host.send(:load_registration_marker, entry)
      assert_equal original_package, marker.dig('launch', 'package_root')
      assert_equal host.candidate, host.send(:load_registration_inventory, entry).fetch('package_root')
      assert_nil host.send(:pending_codex_update)
      refute_path_exists(File.join(host.instance_variable_get(:@state), 'codex/generations'))
    end

    with_reporting_transition_host(reporting_policy: 3) do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      entry = host.send(:registry).entries.first
      marker = host.send(:load_registration_marker, entry)
      original_package = host.candidate
      codex = File.realpath(host.send(:active_codex))
      host.candidate = File.join(paths.fetch(:root), 'package-two')
      contract = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      File.write(contract, JSON.generate(JSON.parse(File.read(contract)).merge('workspaceReportingPolicy' => 4)))
      plan = host.send(:registration_plan_for, entry, package: host.candidate)
      assert(host.send(:registration_restart_required?, [[entry, plan]], codex))
      host.busy = ['active lead and member']
      host.events.clear
      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(original_package, File.realpath(host.instance_variable_get(:@profile)))
      assert_equal(marker, host.send(:load_registration_marker, entry))
      refute(host.events.any? { |event| %i[profile_set sessions_quiesced consumers_restarted].include?(event.first) })
      host.busy = []
      host.events.clear
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]), host.instance_variable_get(:@err).string)
      current = host.send(:load_registration_marker, entry)
      assert_equal(host.candidate, current.dig('launch', 'package_root'))
      assert_equal(plan.argv, current.dig('launch', 'argv'))
      assert_equal(codex, current.dig('launch', 'codex_path'))
      assert_nil(host.send(:pending_codex_update))
      assert(host.events.any? { |event| event.first == :consumers_restarted })
    end
  end

  def test_reporting_three_diagnostic_switch_skips_inventory_and_keeps_forward_recovery
    with_reporting_transition_host(reporting_policy: 3) do |host, paths|
      packages = [host.candidate, File.join(paths.fetch(:root), 'package-two')]
      packages.each do |package|
        path = File.join(package, 'share/workspace-portal/runtime-contract.json')
        File.write(path, JSON.generate(JSON.parse(File.read(path)).merge(
          'livePackageSwitchPolicy' => 1, 'maintenanceStateSchema' => 2, 'maintenancePolicy' => 2, 'maintenanceHeldCompletionPolicy' => 1)))
      end
      # The diagnostic source keeps the predecessor's policy1 predicate.
      host.extend(DevWorkspaceHost::LiveSwitchPolicyOne)
      host.define_singleton_method(:maintenance_control) { |*| raise 'unexpected maintenance inventory or operation' }
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      entry = host.send(:registry).entries.first
      marker = host.send(:load_registration_marker, entry)
      native = File.realpath(host.send(:active_codex))
      host.candidate = packages.last
      plan = host.send(:registration_plan_for, entry, package: host.candidate)
      assert(host.send(:valid_reporting_registration_argv?, marker.dig('launch', 'argv'), entry, packages.first))
      assert(host.send(:valid_reporting_registration_argv?, plan.argv, entry, packages.last))
      refute_equal(marker.dig('launch', 'argv'), plan.argv)
      refute(host.send(:codex_restart_required?, [[entry, plan]], native, package: packages.last, predecessor: packages.first))
      host.busy = ['active lead and member']
      host.fail_activation = true
      host.events.clear

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(packages.last, File.realpath(host.instance_variable_get(:@profile)))
      assert_equal(packages.last, host.send(:pending_codex_update).fetch('package_root'))
      assert_equal(marker, host.send(:load_registration_marker, entry))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(native, File.realpath(host.send(:active_codex)))
      assert_equal(marker, host.send(:load_registration_marker, entry))
      assert_equal(packages.last, host.send(:load_registration_inventory, entry).fetch('package_root'))
      refute(host.events.any? { |event| %i[sessions_quiesced sessions_restored consumers_restarted].include?(event.first) })
      assert_nil(host.send(:pending_codex_update))
      refute_path_exists(File.join(host.instance_variable_get(:@state), 'maintenance'))

      # A later policy-2 target still requires the source-owned maintenance path.
      path = File.join(packages.last, 'share/workspace-portal/runtime-contract.json')
      File.write(path, JSON.generate(JSON.parse(File.read(path)).merge('livePackageSwitchPolicy' => 2)))
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])
      assert(host.send(:maintenance_switch_required?, prepared))
      assert_equal(marker, host.send(:load_registration_marker, entry))
    end
  end

  def test_reporting_package_equivalence_preserves_authorities_and_tool_policy
    with_reporting_transition_host(reporting_policy: 4) do |host, paths|
      assert_equal 0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)])
      entry = host.send(:registry).entries.first
      codex = File.realpath(host.send(:active_codex))
      package = File.join(paths.fetch(:root), 'package-two')
      plan = host.send(:registration_plan_for, entry, package:)
      refute host.send(:registration_restart_required?, [[entry, plan]], codex)

      [File.join(package, 'bin/workspace-portal'), host.instance_variable_get(:@state), host.instance_variable_get(:@profile), entry.fetch('root'),
       'report_to_lead', 'approve', 'required=true'].each do |value|
        changed = plan.dup
        changed.argv = plan.argv.map { |arg| arg.gsub(value, "#{value}-changed") }
        assert host.send(:registration_restart_required?, [[entry, changed]], codex), value
      end
      contract = File.join(package, 'share/workspace-portal/runtime-contract.json')
      File.write(contract, JSON.generate(JSON.parse(File.read(contract)).merge('workspaceReportingPolicy' => 2)))
      assert host.send(:registration_restart_required?, [[entry, plan]], codex)
    end
  end

  def test_profile_preparation_keeps_actual_compatibility_diagnostics_out_of_json
    with_transition_host do |host, paths|
      host.executing_package = host.candidate
      host.send(:root_codex, paths[:old_codex], paths[:current_root])
      command = File.join(host.candidate, 'bin/workspace-host')
      File.write(command, "#!/bin/sh\necho 'contract passed'\necho 'probe diagnostic' >&2\n")
      entry = host.send(:registry).entries.first
      engine = WorkspaceCoordination::Engine.new(state: host.instance_variable_get(:@state),
        package: host.candidate, profile: host.instance_variable_get(:@profile),
        workspace: entry['root'], entry:, fixtures: true)
      host.define_singleton_method(:coordination_engine) { |_entry| engine }
      Dir.chdir(entry['root']) do
        assert_equal 0, host.run('workspace-host', ['prepare', '--source', paths[:source], '--json'])
        result = JSON.parse(host.instance_variable_get(:@out).string)
        assert_equal host.candidate, result['candidatePackage']
        assert_equal 1, result['schema']
        diagnostics = host.instance_variable_get(:@err).string
        assert_equal 2, diagnostics.scan('contract passed').length
        assert_equal 2, diagnostics.scan('probe diagnostic').length
        refute File.symlink?(host.instance_variable_get(:@profile))

        host.instance_variable_get(:@out).truncate(0)
        host.instance_variable_get(:@out).rewind
        File.write(command, "#!/bin/sh\necho 'incompatible contract'\nexit 1\n")
        assert_equal 1, host.run('workspace-host', ['prepare', '--source', paths[:source], '--json'])
        assert_empty host.instance_variable_get(:@out).string
        assert_includes host.instance_variable_get(:@err).string, 'incompatible contract'
        refute File.symlink?(host.instance_variable_get(:@profile))
      end
    end
  end

  def with_ready_coordination_session
    with_transition_host do |host, paths|
      assert_equal 0, host.run('workspace-host', ['switch', '--source', paths[:source]])
      entry = host.send(:registry).entries.first
      slug = 'normally-created'
      runtime = host.send(:instance_runtime, entry)
      directory = File.join(entry['root'], 'work', slug)
      FileUtils.mkdir_p(directory)
      manifest = {'schema' => 2, 'slug' => slug, 'repositories' => [],
        'codex' => {'thread_id' => SecureRandom.uuid, 'socket_path' => runtime[:codex]},
        'creation' => {'state' => 'ready', 'goal_sha256' => 'c' * 64}}
      manifest_path = File.join(directory, 'portal.yml')
      File.write(manifest_path, YAML.dump(manifest))
      File.write(File.join(directory, 'state.md'), "---\nlifecycle: active\n---\n")
      journal = {'schema' => 2, 'slug' => slug, 'goal_sha256' => 'c' * 64,
        'run_codex' => true, 'state' => 'ready', 'model' => 'gpt-6-sol', 'effort' => 'xhigh',
        'agent_team_binding' => "v1.fixture.#{'a' * 64}", 'agent_team_binding_digest' => 'a' * 64}
      path = File.join(entry['root'], 'worktrees', '.locks', "#{slug}.creation.json")
      WorkspaceCoordination.atomic(path, journal)
      catalog = {'schema' => 1, 'repositories' => {}, 'adapters' => {}, 'machines' => {}, 'profileMachine' => nil}
      File.write(File.join(host.candidate, 'share/dev-workspace/coordination.json'), JSON.generate(catalog))
      engine = WorkspaceCoordination::Engine.new(state: host.instance_variable_get(:@state),
        package: host.candidate, profile: host.instance_variable_get(:@profile), workspace: entry['root'],
        entry: entry.merge('socket' => runtime[:codex], 'portalUrl' => 'https://workspace.example.test'), fixtures: true)
      yield host, entry, slug, path, journal, manifest_path, engine
    end
  end

  def test_coordination_accepts_and_preserves_completed_managed_creation_receipt
    with_ready_coordination_session do |host, entry, slug, path, _journal, _manifest_path, engine|
      before = File.binread(path)
      admitted = host.send(:with_coordination_session_admission, entry, slug) { engine.owner(slug) }
      assert_equal slug, admitted['slug']
      assert_equal before, File.binread(path)
      # Idle owners intentionally skip notification admission. Retain actual
      # due work so both active and completed tracking exercise this receipt.
      engine.store.transaction do |data|
        engine.event(data, admitted, {'id' => SecureRandom.uuid, 'kind' => 'fixture'}, 'held')
      end
      host.define_singleton_method(:coordination_engine) { |_entry| engine }
      claimed = []
      dispatched = []
      engine.define_singleton_method(:claim) { |owner_id:| claimed << owner_id; [] }
      engine.define_singleton_method(:dispatch_notifications) do |owner|
        dispatched << owner['id']
        throw :scheduler_tick_completed
      end
      host.define_singleton_method(:dispatch_coordination_collection) { raise 'notification fixture must complete before unrelated collection' }
      catch(:scheduler_tick_completed) { host.send(:run_coordinator, []) }
      assert_empty claimed # Due notifications do not create ordinary claim work.
      assert_equal [admitted['id']], dispatched
      assert_equal before, File.binread(path)
      refute_match(/coordinator.*creation/, host.instance_variable_get(:@err).string)
      File.write(File.join(entry['root'], 'work', slug, 'state.md'), "---\nlifecycle: complete\n---\n")
      catch(:scheduler_tick_completed) { host.send(:run_coordinator, []) }
      assert_empty claimed
      assert_equal [admitted['id'], admitted['id']], dispatched
      assert_equal before, File.binread(path)
      assert_raises(WorkspaceCoordination::Error) { engine.owner(slug) }
    end
  end

  def test_collection_uses_strict_pending_parser_and_retries_legacy_roots_after_recovery
    with_ready_coordination_session do |host, _entry, _slug, _path, _journal, _manifest_path, engine|
      host.define_singleton_method(:coordination_engine) { |_selected| engine }
      state = host.instance_variable_get(:@state)
      root = File.join(state, 'codex')
      current = File.join(root, 'current')
      output = File.realpath(RbConfig.ruby)[%r{\A/nix/store/[^/]+}]
      raise 'the collector tests require the repository Nix environment' unless output
      File.unlink(current)
      File.symlink(output, current)
      history = File.join(root, 'generations', '1')
      FileUtils.mkdir_p(File.dirname(history))
      File.symlink(output, history)
      pending = host.send(:pending_codex_file)
      File.write(pending, '{"schema":1,"schema":1}', mode: 'w', perm: 0o600)
      assert_equal 1, host.run('workspace-host', %w[coordination gc --apply --json])
      assert_includes host.instance_variable_get(:@err).string, 'pending record'
      assert File.symlink?(history)

      assert_raises(DevWorkspaceHost::Error) do
        host.send(:write_pending_codex_update, host.candidate, host.send(:active_codex), [])
      end
      assert_equal('{"schema":1,"schema":1}', File.binread(pending))
      # Model separately recovered bytes. The publisher preserves an
      # ambiguous existing target, and collection remains passive.
      target = host.send(:pending_codex_target, host.candidate, host.send(:active_codex), [])
      WorkspaceCoordination.atomic(pending, target)
      out = host.instance_variable_get(:@out)
      out.truncate(0)
      out.rewind
      assert_equal 0, host.run('workspace-host', %w[coordination gc --apply --json])
      result = JSON.parse(out.string)
      assert result['preserved'].any? { |item| item['reason'].include?('Codex transition is pending') }
      assert File.symlink?(history)

      File.unlink(pending)
      out.truncate(0)
      out.rewind
      assert_equal 0, host.run('workspace-host', %w[coordination gc --apply --json])
      assert_equal ['codex_generation_root'], JSON.parse(out.string)['removed'].map { |item| item['kind'] }
      refute File.symlink?(history)
      assert_equal output, File.readlink(current)
    end
  end

  def test_coordination_rejects_unfinished_malformed_and_mismatched_creation_receipts
    with_ready_coordination_session do |host, entry, slug, path, journal, manifest_path, _engine|
      invalid = [journal.merge('state' => 'creating', 'tmux_identity' => 'd' * 64),
        journal.merge('slug' => 'another-session'), journal.merge('goal_sha256' => 'e' * 64),
        journal.merge('agent_team_binding_digest' => 'f' * 64)]
      invalid.each do |record|
        WorkspaceCoordination.atomic(path, record)
        assert_raises(DevWorkspaceHost::Error) do
          host.send(:with_coordination_session_admission, entry, slug) { flunk 'invalid receipt was admitted' }
        end
        assert_equal record, JSON.parse(File.read(path))
      end
      WorkspaceCoordination.atomic(path, journal)
      manifest = YAML.safe_load(File.read(manifest_path))
      manifest['creation']['state'] = 'creating'
      File.write(manifest_path, YAML.dump(manifest))
      assert_raises(WorkspaceCoordination::Error) do
        host.send(:with_coordination_session_admission, entry, slug) { flunk 'unfinished manifest was admitted' }
      end
      File.write(path, '{"schema":2,"schema":2}')
      File.write(manifest_path, YAML.dump(manifest.merge('creation' => {'state' => 'ready', 'goal_sha256' => 'c' * 64})))
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:with_coordination_session_admission, entry, slug) { flunk 'malformed journal was admitted' }
      end
    end
  end

  def with_interleaved_workspace_switches
    with_transition_host do |host, paths|
      source = paths.fetch(:source)
      assert_equal(0, host.run('workspace-host', ['switch', '--source', source]))
      second = make_package(paths.fetch(:root), 'package-two')
      third = make_package(paths.fetch(:root), 'package-three')
      host.candidate = second
      wait = host.method(:wait_for_codex_sockets)
      intercepted = false
      callback = proc { yield host, source, second, third }
      host.define_singleton_method(:wait_for_codex_sockets) do
        unless intercepted || @inventory_transition
          intercepted = true
          callback.call
        end
        wait.call
      end
      yield host, source, second, third, :run
    end
  end

  def test_interleaved_switch_waits_for_pending_owner_then_retries_successfully
    with_interleaved_workspace_switches do |host, source, second, third, phase|
      profile = host.instance_variable_get(:@profile)
      if phase == :run
        assert_equal(0, host.run('workspace-host', ['switch', '--source', source]), host.instance_variable_get(:@err).string)
        assert_equal(second, File.realpath(profile))
        assert_nil(host.send(:pending_codex_update))
        assert_equal(0, host.run('workspace-host', ['switch', '--source', source]), host.instance_variable_get(:@err).string)
        assert_equal(third, File.realpath(profile))
        assert_nil(host.send(:pending_codex_update))
      else
        host.candidate = third
        path = host.send(:pending_codex_file)
        pending = [File.stat(path).ino, File.binread(path)]
        root = host.send(:active_codex)
        before = host.events.length
        assert_equal(1, host.run('workspace-host', ['switch', '--source', source]))
        assert_includes(host.instance_variable_get(:@err).string, 'A workspace activation is already handling Codex reconciliation.')
        assert_equal(second, File.realpath(profile))
        assert_equal(root, host.send(:active_codex))
        assert_equal(pending, [File.stat(path).ino, File.binread(path)])
        refute(host.events.drop(before).any? { |event| %i[configured sessions_quiesced sessions_restored consumers_restarted profile_set].include?(event.first) })
      end
    end
  end

  def test_interleaved_switch_completion_cannot_clear_or_restore_new_generation
    with_interleaved_workspace_switches do |host, source, _, third, phase|
      profile = host.instance_variable_get(:@profile)
      if phase == :run
        assert_equal(1, host.run('workspace-host', ['switch', '--source', source]))
        assert_equal(third, File.realpath(profile))
        assert_equal(third, host.send(:pending_codex_update)['package_root'])
        assert_match(/superseded/, host.instance_variable_get(:@err).string)
        refute(host.events.any? { |event| event.first == :sessions_restored })
      else
        # An external selection still invalidates the first owner's ability
        # to finish. Simulate it independently of supported publisher entry.
        host.events.clear
        host.send(:system!, 'nix-env', '--profile', profile, '--set', third)
        target = host.send(:pending_codex_target, third, host.send(:active_codex), host.send(:registration_plans, package: third))
        WorkspaceCoordination.atomic(host.send(:pending_codex_file), target)
      end
    end
  end

  def test_suspended_ledger_resumes_without_discarding_queued_state
    with_transition_host do |host, paths|
      assert_equal 0, host.run('workspace-host', ['switch', '--source', paths[:source]])
      store = host.send(:coordination_store)
      contract = File.join(host.candidate, 'share/dev-workspace/coordination-contract.json')
      File.write(contract, JSON.generate(WorkspaceCoordination::CONTRACT))
      store.transaction { |data| data['suspended'] = true }
      before = store.read.reject { |key, _| %w[suspended revision].include?(key) }
      assert_equal 0, host.run('workspace-host', ['resume'])
      refute store.read['suspended']
      assert_equal before, store.read.reject { |key, _| %w[suspended revision].include?(key) }
    end
  end

  def test_selected_registration_uses_real_activation_path_with_machine_catalog
    with_transition_host do |host, paths|
      assert_equal 0, host.run('workspace-host', ['switch', '--source', paths[:source]])
      catalog = {'schema' => 1, 'repositories' => {'configuration' => {'remote' => 'git@github.com:example/configuration.git'}}, 'profileMachine' => 'example:host',
        'adapters' => {'confctl' => {'protocol' => 1, 'command' => RbConfig.ruby}},
        'machines' => {'example:host' => {'id' => 'example:host', 'aliases' => [], 'adapter' => 'confctl', 'configurationRepository' => 'configuration', 'selector' => 'fixture'}}}
      File.write(File.join(host.candidate, 'share/dev-workspace/coordination.json'), JSON.generate(catalog))
      host.instance_variable_set(:@coordination_catalog, WorkspaceCoordination::Catalog.new(host.candidate, fixtures: true))
      host.define_singleton_method(:activate_installed) do |command|
        DevWorkspaceHost::Host.instance_method(:activate_installed).bind(self).call(command)
      end
      host.define_singleton_method(:system_env!) do |environment, command, *argv|
        raise 'wrong activation command' unless argv == ['_activate']
        previous = @env
        @env = environment
        send(:activate, [])
      ensure
        @env = previous
      end
      entry = host.send(:registry).entries.first
      assert_equal 0, host.run('workspace-host', ['register', entry['name'], entry['root'], '--hostname', 'replacement.example.test', '--replace']), host.instance_variable_get(:@err).string
      assert_equal 'replacement.example.test', host.send(:registry).entries.first['hostname']
      File.write(File.join(host.candidate, 'share/dev-workspace/coordination-contract.json'), JSON.generate(WorkspaceCoordination::CONTRACT))
      before_registry = File.binread(host.send(:registry).path)
      owner_id = SecureRandom.uuid
      store = host.send(:coordination_store)
      store.transaction do |data|
        data['owners'][owner_id] = {'id' => owner_id, 'identity' => 'sha256:' + ('a' * 64), 'workspace' => entry['root'], 'workspaceName' => entry['name'],
          'slug' => 'review-owner', 'thread' => SecureRandom.uuid, 'socket' => '/fixture/socket', 'portalUrl' => 'https://workspace.example.test/review-owner/', 'bootstrap' => false, 'fence' => nil}
        id = SecureRandom.uuid
        data['reservations'][id] = {'id' => id, 'ownerId' => owner_id, 'machine' => 'example:host', 'target' => 'example:host',
          'state' => 'held', 'revision' => 1, 'sequence' => 1, 'mode' => 'deploy_first', 'approvalId' => SecureRandom.uuid, 'integrationObligations' => [], 'history' => []}
      end
      assert_equal 4, host.run('workspace-host', ['register', entry['name'], entry['root'], '--hostname', 'blocked.example.test', '--replace'])
      assert_equal before_registry, File.binread(host.send(:registry).path)
      # Old selection helpers still enter _activate without reconciliation authority.
      host.instance_variable_get(:@env)['DEV_WORKSPACE_ACTIVATION'] = '1'
      assert_equal 4, host.run('workspace-host', ['_activate'])
    end
  end

  def test_suspend_compensates_service_failure_before_teardown_finishes
    with_transition_host do |host, paths|
      assert_equal 0, host.run('workspace-host', ['switch', '--source', paths[:source]])
      store = host.send(:coordination_store)
      store.transaction { |data| data['suspended'] = true }
      store.transaction { |data| data['suspended'] = false }
      original = host.method(:stop_auto_archive_services)
      failed = false
      host.define_singleton_method(:stop_auto_archive_services) do |*args|
        unless failed
          failed = true
          raise DevWorkspaceHost::Error, 'injected early service stop failure'
        end
        original.call(*args)
      end
      host.events.clear
      assert_equal 1, host.run('workspace-host', ['suspend'])
      refute store.read['suspended']
      assert_includes host.events, [:configured]
    end
  end

  def test_installed_coordination_guide_is_available_from_an_unchanged_workspace
    with_transition_host do |host, paths|
      assert_equal 0, host.run('workspace-host', ['switch', '--source', paths[:source]])
      %w[coordination.md coordination-operations.md].each do |name|
        FileUtils.cp(File.expand_path("../../docs/#{name}", __dir__), File.join(host.candidate, 'share/dev-workspace', name))
      end
      assert_equal 0, host.run('workspace-host', ['coordination', 'guide'])
      output = host.instance_variable_get(:@out).string
      assert_includes output, '# Resource claims and session notifications'
      assert_includes output, '# Coordination operations and recovery'
      assert_includes output, host.candidate
      refute File.exist?(File.join(host.send(:registry).entries.first['root'], 'docs/coordination.md'))
    end
  end

  def test_busy_switch_preserves_consumers_and_launch_marker_across_catalog_changes
    [nil, 'b' * 64].each do |digest|
      with_transition_host do |host, paths|
        assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
        entry = host.send(:registry).entries.fetch(0)
        marker = host.send(:load_registration_marker, entry)
        host.events.clear
        host.busy = ['lead and member are active']
        host.registration_digest = digest
        host.candidate = make_package(paths.fetch(:root), 'package-two')

        assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
        assert_equal(host.candidate, File.realpath(host.instance_variable_get(:@profile)))
        refute(host.events.any? { |event| %i[sessions_quiesced sessions_restored consumers_restarted].include?(event.first) })
        assert_includes(host.events, [:configured])
        assert_equal(marker, host.send(:load_registration_marker, entry))
        assert_equal(host.candidate, host.send(:load_registration_inventory, entry).fetch('package_root'))
        assert_nil(host.send(:pending_codex_update))
      end
    end
  end

  def test_busy_switch_refuses_missing_malformed_or_incompatible_launch_evidence
    %i[missing malformed argv capacity legacy].each do |mismatch|
      with_transition_host do |host, paths|
        assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
        entry = host.send(:registry).entries.fetch(0)
        marker_path = host.send(:registration_marker_path, entry)
        case mismatch
        when :missing then File.unlink(marker_path)
        when :malformed then File.write(marker_path, '{}')
        when :argv then host.registration_argv = []
        when :capacity then host.registration_capacity = 2
        when :legacy
          contract = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
          data = JSON.parse(File.read(contract))
          data.delete('livePackageSwitchPolicy')
          File.write(contract, JSON.generate(data))
        end
        predecessor = host.candidate
        host.candidate = make_package(paths.fetch(:root), 'package-two')
        host.busy = ['active member']
        host.events.clear

        assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]), mismatch.to_s)
        assert_equal(predecessor, File.realpath(host.instance_variable_get(:@profile)))
        refute(host.events.any? { |event| event.first == :profile_set })
        assert_equal(host.candidate, host.send(:pending_codex_update).fetch('package_root'))
        host.busy = []
        assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
        assert_includes(host.events, [:consumers_restarted])
      end
    end
  end

  def test_switch_checks_and_adopts_the_candidates_binary
    with_transition_host do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      host.instance_variable_get(:@env).delete('DEV_WORKSPACES_SYSTEM_CODEX')
      host.candidate = make_package(paths.fetch(:root), 'package-two')
      codex = make_codex(paths.fetch(:root), 'codex-candidate')
      bundled = File.join(host.candidate, 'libexec/codex/bin/codex')
      FileUtils.mkdir_p(File.dirname(bundled))
      File.symlink(codex, bundled)
      host.events.clear
      host.busy = ['active lead']

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(File.realpath(codex), host.send(:pending_codex_update).fetch('codex_path'))
      assert(host.events.any? { |event| event == [:registration_probed, File.realpath(codex), 'a' * 64] })
      host.busy = []
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(File.realpath(codex), File.realpath(host.send(:active_codex)))
    end
  end

  def test_failed_live_activation_retains_forward_target_and_retries_while_busy
    with_transition_host do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      host.busy = ['active lead']
      host.candidate = make_package(paths.fetch(:root), 'package-two')
      host.fail_activation = true
      host.events.clear

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(host.candidate, File.realpath(host.instance_variable_get(:@profile)))
      assert_equal(host.candidate, host.send(:pending_codex_update).fetch('package_root'))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      refute(host.events.any? { |event| %i[sessions_quiesced sessions_restored consumers_restarted].include?(event.first) })
      assert_nil(host.send(:pending_codex_update))
    end
  end
end

class WorkspaceHostTest < Minitest::Test
  def test_candidate_upgrade_entry_refuses_stale_generation_and_foreign_ownership
    with_ready_coordination_session do |host, entry, slug, _path, _journal, _manifest, engine|
      owner = host.send(:with_coordination_session_admission, entry, slug) { engine.owner(slug) }
      host.define_singleton_method(:coordination_engine) { |_entry, **_options| engine }
      foreign_candidate = make_package(File.dirname(host.candidate), 'reporting-candidate')
      host.executing_package = foreign_candidate
      prepared = false
      host.define_singleton_method(:prepare_profile) { |*| prepared = true; raise 'should refuse before preparation' }
      common = ['coordination', 'candidate-prepare', slug, '--as-is', '--source', entry['root'],
        '--owner', owner['id'], '--reservation', SecureRandom.uuid, '--request', '/unused-request']
      token = host.send(:profile_link_token)
      assert_equal 3, host.run('workspace-host', common + ['--expected-profile-token', 'stale-token'])
      assert_equal 4, host.run('workspace-host', common + ['--expected-profile-token', token])
      refute prepared
      assert_equal token, host.send(:profile_link_token)
      assert_empty engine.store.read['jobs']
      assert_equal owner['id'], engine.store.read['owners'].values.first['id']
    end
  end
end
