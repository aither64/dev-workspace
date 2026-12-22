# frozen_string_literal: true

require_relative 'suspension_test'
require_relative '../support/live_switch_policy_one'
require_relative '../support/live_switch_policy_two'
require_relative '../support/live_switch_policy_three'

class WorkspaceHostTest < Minitest::Test
  def test_maintenance_worker_proves_forced_and_partial_source_stops_before_validation
    %i[fresh forced_return gap partial].each do |scenario|
      with_source_checkpoint_worker(scenario) do |host, operation, events, sources|
        original = JSON.parse(JSON.generate(operation.fetch('preparation')))
        host.send(:maintenance_worker_command, [operation.fetch('operationId')])
        assert_equal(scenario == :fresh || scenario == :forced_return ? 'complete' : 'cancelled', operation.fetch('phase'))
        assert(operation.fetch('sourcesStopped'))
        assert_equal(original, operation.fetch('preparation'))
        stopped = events.select { |event| event.is_a?(Array) && event.first == :service_stop }.map(&:last)
        assert_equal(sources.select { |_, initially_live| initially_live }.keys, stopped)
        assert_operator(events.index(:source_checkpoint), :<, events.index(:activation_intent))
        if %i[gap partial].include?(scenario)
          assert_operator(events.index(:source_checkpoint), :<, events.index(:full_validation))
          assert_includes(events, [:activation_package, operation.fetch('sourcePackage')])
          assert_equal('source-recovered', operation.fetch('outcome'))
        end
      end
    end
  end

  def test_maintenance_worker_source_proof_refusal_retains_hold_and_retries_only_original
    with_source_checkpoint_worker(:partial, refuse: true) do |host, operation, events, _sources|
      original = JSON.parse(JSON.generate(operation.fetch('preparation')))
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_worker_command, [operation.fetch('operationId')]) }
      assert_includes(error.message, 'source proof uncertain')
      refute(operation.fetch('sourcesStopped', false))
      assert_equal('recovery-required', operation.fetch('phase'))
      assert_empty(events & %i[activation_intent profile continuation terminals_restored writers_restored])
      assert_equal(original, operation.fetch('preparation'))
      operation['fixtureRefusal'] = false
      host.send(:maintenance_worker_command, [operation.fetch('operationId')])
      assert_equal('source-recovered', operation.fetch('outcome'))
      assert_equal(1, events.count { |event| event.is_a?(Array) && event.first == :service_stop })
    end
  end

  def test_maintenance_worker_interrupted_stop_checks_inventory_before_source_effects
    [
      [:partial, '{"version":1,"disposition":"retained","phases":["preparation-reserving"],"reason":"retained"}'],
      [:gap, '{"version":1,"disposition":"unknown","phases":[],"reason":"unverified"}']
    ].each do |scenario, reply|
      with_source_checkpoint_worker(scenario) do |host, operation, events, sources|
        package = operation.fetch('sourcePackage')
        original = JSON.parse(JSON.generate(operation.fetch('preparation')))
        write_snajpagent_inventory_fixture(package, reply)
        error = assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_worker_command, [operation.fetch('operationId')]) }
        assert_includes(error.message, 'Cannot switch workspace packages')
        refute(operation.fetch('sourcesStopped', false))
        refute(events.any? { |event| event.is_a?(Array) && %i[source_proof service_stop].include?(event.first) })
        assert_empty(events & %i[source_checkpoint full_validation activation_intent profile continuation])
        assert_equal(original, operation.fetch('preparation'))

        write_snajpagent_inventory_fixture(package, '{"version":1,"disposition":"absent","phases":[]}')
        host.send(:maintenance_worker_command, [operation.fetch('operationId')])
        assert_equal('source-recovered', operation.fetch('outcome'))
        assert(operation.fetch('sourcesStopped'))
        stopped = events.select { |event| event.is_a?(Array) && event.first == :service_stop }.map(&:last)
        assert_equal(sources.select { |_, initially_live| initially_live }.keys, stopped)
        assert_operator(events.index(:source_checkpoint), :<, events.index(:full_validation))
      end
    end
  end

  def test_maintenance_worker_recovery_does_not_repeat_a_stop_that_lost_its_checkpoint
    with_source_checkpoint_worker(:partial) do |host, operation, events, _sources|
      control = host.method(:maintenance_control)
      fail_checkpoint = true
      host.define_singleton_method(:maintenance_control) do |request, **options|
        if request.fetch('action') == 'sources-stopped' && fail_checkpoint
          fail_checkpoint = false
          raise DevWorkspaceHost::Error, 'worker lost before stop checkpoint'
        end
        control.call(request, **options)
      end
      assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_worker_command, [operation.fetch('operationId')]) }
      assert_equal(1, events.count { |event| event.is_a?(Array) && event.first == :service_stop })
      refute(operation.fetch('sourcesStopped', false))
      refute_includes(events, :activation_intent)
      host.send(:maintenance_worker_command, [operation.fetch('operationId')])
      assert_equal(1, events.count { |event| event.is_a?(Array) && event.first == :service_stop })
      assert_equal('source-recovered', operation.fetch('outcome'))
    end
  end

  def test_maintenance_activation_starts_granted_native_before_target_claim_check
    with_maintenance_worker do |host, operation, _events|
      host.instance_variable_set(:@maintenance_operation, operation.fetch('operationId'))
      host.instance_variable_set(:@maintenance_drained, true)
      candidate = make_package(File.dirname(operation.fetch('sourcePackage')), 'package-two')
      prepared = operation.fetch('preparation')
      prepared['candidatePackage'] = operation['candidatePackage'] = operation['activationPackage'] = candidate
      operation.merge!('schema' => 2, 'sourcesStopped' => true, 'cutoverIntent' => true, 'activationIntent' => true)
      environment = {'DEV_WORKSPACE_CLAIM_ID' => 'held', 'DEV_SESSION_SLUG' => 'owner', 'DEV_SESSION_WORKSPACE' => '/workspace'}
      prepared['coordinationEnvironment'] = environment
      host.instance_variable_set(:@env, host.instance_variable_get(:@env).merge(environment))
      native = operation.fetch('preparation').fetch('candidateCodex')
      plans = host.send(:registration_plans, package: candidate)
      sequence = []
      host.define_singleton_method(:validate_candidate_preparation!) do |target, **|
        raise DevWorkspaceHost::Error, 'native unavailable outside retained cutover' unless maintenance_retained_claim?(target)
        [native, native, plans, []]
      end
      host.define_singleton_method(:codex_restart_required?) { |*, **| true }
      host.define_singleton_method(:maintenance_terminal_sessions) { |_| [] }
      host.define_singleton_method(:stop_auto_archive_services) { sequence << :stop_timers }
      pending_writer = host.method(:write_pending_codex_update)
      host.define_singleton_method(:write_pending_codex_update) do |*arguments, **keywords|
        sequence << :pending
        pending_writer.call(*arguments, **keywords)
      end
      startup = {'pending' => false, 'enabled' => prepared.fetch('sourceMaintenanceTarget')}
      host.define_singleton_method(:maintenance_startup_selection) { startup }
      host.define_singleton_method(:maintenance_startup_request) do |*|
        startup.merge!('pending' => true, 'operationId' => operation.fetch('operationId'),
                       'candidatePackage' => candidate, 'sourceProfileToken' => prepared.fetch('profileToken'))
        sequence << :stage
      end
      host.define_singleton_method(:authorize_maintenance_startup) do |_|
        startup['authorizedProfileToken'] = profile_link_token
        sequence << :grant
      end
      host.define_singleton_method(:adopt_codex) { |_| sequence << :adopt }
      host.define_singleton_method(:install_links) { |**| sequence << :links }
      ordinary_system = host.method(:system!)
      host.define_singleton_method(:system!) do |*argv|
        sequence << argv
        ordinary_system.call(*argv) if argv.first == 'nix-env'
      end
      host.define_singleton_method(:wait_for_codex_sockets) { sequence << :native_ready }
      host.define_singleton_method(:activate_installed) do |_|
        raise 'claim checked before native is ready' unless sequence.include?(:native_ready)
        sequence << :target_activation
      end
      # Exercise production orchestration, not the worker fixture's activation stub.
      activate = DevWorkspaceHost::Host.instance_method(:activate_candidate).bind(host)
      host.fail_set_after_profile = true
      host.send(:with_transition_lock) do
        error = assert_raises(DevWorkspaceHost::Error) { activate.call(candidate, prepared:) }
        assert_includes(error.message, 'injected post-commit profile selection failure')
      end
      assert_equal candidate, File.realpath(host.instance_variable_get(:@profile))
      refute startup.key?('authorizedProfileToken')
      refute_includes sequence, :native_ready
      refute_includes sequence, :target_activation
      activation = host.send(:with_transition_lock) { activate.call(candidate, prepared:) }
      start = ['systemctl', '--user', 'start', 'workspace-codex@example-workspace.service']
      assert_operator sequence.index(:grant), :<, sequence.index(start)
      assert_operator sequence.index(:links), :<, sequence.index(start)
      assert_operator sequence.index(start), :<, sequence.index(:target_activation)
      assert_equal candidate, activation.fetch('candidate')
      assert_equal activation.fetch('pending'), host.send(:pending_codex_update)
      refute sequence.flatten.any? { |v| v.to_s.include?('workspace-portal@') }
    ensure
      activation&.fetch('pendingCustody')&.first&.close
    end
  end

  def test_activation_repair_admission_and_forward_worker_keep_original_operation
    [nil, :sourceRecovered, :sourcesStopped, :activationNative].each do |fault|
      with_maintenance_worker do |host, operation, events|
        environment = {'DEV_WORKSPACE_CLAIM_ID' => 'retained', 'DEV_SESSION_SLUG' => 'owner', 'DEV_SESSION_WORKSPACE' => '/workspace'}
        prepared = operation.fetch('preparation')
        prepared['coordinationEnvironment'] = environment
        operation.merge!('schema' => 2, 'cutoverIntent' => true, 'sourcesStopped' => true, 'activationIntent' => true,
                         'candidatePackage' => prepared.fetch('candidatePackage'),
                         'activationPackage' => prepared.fetch('candidatePackage'), 'activationNative' => prepared.fetch('candidateCodex'),
                         'activationPlansDigest' => prepared.fetch('plansDigest'), 'phase' => 'recovery-required')
        operation[fault.to_s] = fault == :sourceRecovered if fault
        host.define_singleton_method(:require_coordination_profile_claim!) { |_| nil }
        candidate = host.send(:package_root)
        host.define_singleton_method(:coordination_build) { |_| candidate + "\n" }
        File.write(File.join(host.instance_variable_get(:@state), 'maintenance', operation.fetch('operationId'), 'worker.lock'), '')
        original_profile = File.realpath(host.instance_variable_get(:@profile))
        args = [operation.fetch('operationId'), ['--source', prepared.fetch('source'), '--from-candidate']]
        if fault
          assert_raises(DevWorkspaceHost::Error) { host.send(:recover_maintenance_activation, *args) }
          refute_includes events, :profile
        else
          host.send(:recover_maintenance_activation, *args)
          assert_equal 'complete', operation.fetch('phase')
          assert_includes events, :continuation
          refute_includes events, :wait
        end
        assert_equal original_profile, File.realpath(host.instance_variable_get(:@profile))
      end
    end
  end

  def test_maintenance_pause_failure_cancels_and_restores_source
    with_maintenance_worker do |host, operation, events|
      original = host.method(:maintenance_control)
      host.define_singleton_method(:maintenance_control) do |request, **options|
        case request.fetch('action')
        when 'pause'
          raise DevWorkspaceHost::Error, 'pause-interrupt-timeout'
        when 'cancel'
          operation['cancelRequested'] = true
          {'status' => 'cancelled'}
        else
          original.call(request, **options)
        end
      end
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_worker_command, [operation.fetch('operationId')]) }
      assert_equal('pause-interrupt-timeout', error.message)
      assert_equal('cancelled', operation.fetch('phase'))
      assert(operation.fetch('restoration').fetch('completed'))
      assert_includes(events, :continuation)
      assert_empty(events & %i[native_stop activation_intent profile])
    end
  end

  def test_candidate_cancellation_repair_keeps_source_and_finishes_original_operation
    with_maintenance_worker(cancel: true) do |host, operation, events|
      operation['schema'] = 2
      operation['cancelRequested'] = true
      state = host.instance_variable_get(:@state)
      File.write(File.join(state, 'maintenance', operation.fetch('operationId'), 'worker.lock'), '')
      File.write(File.join(state, 'maintenance', operation.fetch('operationId'), 'operation.json'), '{}')
      host.singleton_class.remove_method(:require_no_unfinished_lifecycle_operations!)
      control = host.method(:maintenance_control)
      host.define_singleton_method(:maintenance_control) do |request, **options|
        if request.fetch('action') == 'active'
          {'status' => operation.fetch('phase'), 'operation' => operation}
        else
          control.call(request, **options)
        end
      end
      host.define_singleton_method(:coordination_source_identity) { |_source| {'head' => 'same'} }
      host.define_singleton_method(:coordination_build) { |_source| candidate + "\n" }
      source = operation.fetch('preparation').fetch('source')
      profile = File.realpath(host.instance_variable_get(:@profile))
      host.send(:recover_maintenance_cancellation, operation.fetch('operationId'), ['--source', source, '--from-candidate'])
      assert_equal('cancelled', operation.fetch('phase'))
      assert(operation.fetch('restoration').fetch('completed'))
      assert_equal(profile, File.realpath(host.instance_variable_get(:@profile)))
      assert_empty(events & %i[native_stop activation_intent profile])
    end
  end

  def test_reporting_reader_bridge_owns_pre_stop_policy_four_validation
    with_reporting_transition_host(reporting_policy: 3) do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      entry = host.send(:registry).entries.first
      marker = host.send(:load_registration_marker, entry)
      bridge = File.join(paths.fetch(:root), 'package-two')
      target = make_package(paths.fetch(:root), 'reporting-four')
      [[bridge, 3], [target, 4]].each do |package, policy|
        path = File.join(package, 'share/workspace-portal/runtime-contract.json')
        File.write(path, JSON.generate(JSON.parse(File.read(path)).merge('workspaceReportingPolicy' => policy,
          'maintenanceStateSchema' => 2, 'maintenancePolicy' => 2, 'maintenanceHeldCompletionPolicy' => 1)))
      end
      # Fake only the target helper transport; the source decoder stays real.
      builder = method(:maintenance_test_argv)
      decoded = []
      host.define_singleton_method(:run_registration_helper) do |package, selected|
        decoded << package
        argv = builder.call(package, @state, selected.fetch('root'), @profile,
          JSON.parse(File.read(File.join(package, 'share/workspace-portal/runtime-contract.json'))).fetch('workspaceReportingPolicy'), false)
        JSON.generate('schema' => 1, 'argv' => argv, 'digest' => 'a' * 64,
          'policy' => 1, 'required_native_child_threads' => 0, 'states' => [])
      end
      host.define_singleton_method(:registration_plan_for) do |selected, package: package_root|
        DevWorkspaceHost::Host.instance_method(:registration_plan_for).bind_call(self, selected, package:)
      end
      host.candidate = bridge
      host.busy = ['active lead']
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]), host.instance_variable_get(:@err).string)
      assert_equal(marker, host.send(:load_registration_marker, entry))
      host.candidate = target
      host.executing_package = bridge
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])
      assert_equal(bridge, prepared.fetch('sourcePackage'))
      assert(host.send(:maintenance_switch_required?, prepared))
      operation = nil
      host.define_singleton_method(:maintenance_control) do |request, **|
        operation = request.fetch('operation') if request.fetch('action') == 'prepare'
        raise DevWorkspaceHost::Error, 'fixture journal captured'
      end
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:start_maintenance_switch, prepared) }
      assert_equal('fixture journal captured', error.message)
      assert_equal(bridge, operation.fetch('sourcePackage'))
      refute_equal(marker.dig('launch', 'package_root'), operation.fetch('sourcePackage'))
      directory = File.join(host.instance_variable_get(:@state), 'maintenance', operation.fetch('operationId'))
      FileUtils.mkdir_p(directory, mode: 0o700)
      host.define_singleton_method(:maintenance_control) do |request, **|
        case request.fetch('action')
        when 'inspect' then {'operation' => operation}
        when 'worker-claim' then {'status' => 'worker-owned'}
        when 'pause' then {'status' => 'ready'}
        when 'writers-drained' then raise DevWorkspaceHost::Error, 'fixture pre-stop validated'
        when 'recovery-required' then {'status' => 'recovery-required'}
        else raise "unexpected fixture action #{request['action']}"
        end
      end
      before = decoded.count(target)
      host.events.clear
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_worker_command, [operation.fetch('operationId')]) }
      assert_equal('fixture pre-stop validated', error.message)
      assert_operator(decoded.count(target), :>, before)
      assert_equal(bridge, File.realpath(host.instance_variable_get(:@profile)))
      assert_equal(marker, host.send(:load_registration_marker, entry))
      refute(host.events.any? { |event| %i[sessions_quiesced consumers_restarted profile_set].include?(event.first) })
    end
  end

  def test_observer_policy_cutover_uses_frozen_source_maintenance_predicate
    with_maintenance_transition_host do |host, paths, source|
      path = File.join(source, 'share/workspace-portal/runtime-contract.json')
      source_contract = JSON.parse(File.read(path)).merge('livePackageSwitchPolicy' => 1,
        'workspaceReportingPolicy' => 3, 'maintenanceStateSchema' => 2, 'maintenancePolicy' => 2)
      File.write(path, JSON.generate(source_contract))
      candidate_contract = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      File.write(candidate_contract, JSON.generate(JSON.parse(File.read(candidate_contract)).merge('livePackageSwitchPolicy' => 2)))
      entry = host.send(:registry).entries.first
      codex = File.realpath(host.send(:active_codex))
      source_plan = host.send(:registration_plan_for, entry, package: source)
      host.send(:write_registration_marker, entry, codex, source_plan)
      host.extend(DevWorkspaceHost::LiveSwitchPolicyOne)
      host.busy = ['active lead']
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source), '--from-candidate'], from_candidate: true)
      assert_equal(host.candidate, prepared.fetch('candidatePackage'))
      assert(host.send(:live_package_switch_contract?, source))
      refute(host.send(:live_package_switch_contract?, host.candidate))
      assert(host.send(:maintenance_switch_required?, prepared), 'same-native policy boundary requires ordinary maintenance')
      assert_equal(source, prepared.fetch('sourcePackage'))
      assert_equal(codex, prepared.fetch('candidateCodex'))
      assert_equal(60, prepared.fetch('pauseTimeout'))
      refute(host.events.any? { |event| event.last.to_s.start_with?('workspace-maintenance@') })
    end
  end

  def test_monitor_helper_epoch_routes_frozen_reporting_four_source_through_maintenance
    [2, 3].each do |source_policy|
      with_reporting_transition_host(reporting_policy: 4, live_switch_policy: source_policy) do |host, paths|
        source = host.candidate
        source_contract = DevWorkspaceHost::RUNTIME_CONTRACT.merge('livePackageSwitchPolicy' => source_policy)
        # The frozen helper predates automatic goals and retains three tools.
        source_contract.delete('codexAutomaticGoals')
        source_contract.delete('sessionTasks')
        File.write(File.join(source, 'share/workspace-portal/runtime-contract.json'), JSON.generate(source_contract))
        host.extend(source_policy == 2 ? DevWorkspaceHost::LiveSwitchPolicyTwo : DevWorkspaceHost::LiveSwitchPolicyThree)
        assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
        entry = host.send(:registry).entries.first
        marker = host.send(:load_registration_marker, entry)
        native = File.realpath(host.send(:active_codex))
        host.executing_package = source
        host.candidate = File.join(paths.fetch(:root), 'package-two')
        plan = host.send(:registration_plan_for, entry, package: host.candidate)
        assert(host.send(:valid_reporting_registration_argv?, plan.argv, entry, host.candidate))
        assert(host.send(:marker_has_semantics?, marker, native, plan), 'same native and reporting-4 invocation')
        refute(host.send(:codex_restart_required?, [[entry, plan]], native, package: host.candidate, predecessor: source), 'same-policy source remains live')

        # Compare against the current package contract; this must route to the
        # already selected source's ordinary maintenance path before selection.
        contract = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
        # Keep the optional goal tool absent to isolate the helper-epoch cutover.
        current_contract = DevWorkspaceHost::RUNTIME_CONTRACT.reject { |key, _| %w[codexAutomaticGoals sessionTasks].include?(key) }
        File.write(contract, JSON.generate(current_contract))
        prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])
        assert_equal(native, prepared.fetch('candidateCodex'))
        assert_equal(source, prepared.fetch('sourcePackage'))
        assert(host.send(:maintenance_switch_required?, prepared), 'new compiled helper requires source-owned maintenance')
        host.events.clear
        operation = nil
        host.define_singleton_method(:maintenance_control) do |request, **|
          raise "unexpected fixture action #{request.fetch('action')}" unless request.fetch('action') == 'prepare'
          operation = request.fetch('operation')
          raise DevWorkspaceHost::Error, 'fixture captured source admission'
        end
        error = assert_raises(DevWorkspaceHost::Error) { host.send(:start_maintenance_switch, prepared) }
        assert_equal('fixture captured source admission', error.message)
        assert_equal(prepared.fetch('switchOperationId'), operation.fetch('operationId'))
        assert_equal(source, operation.fetch('sourcePackage'))
        assert_equal(host.candidate, operation.fetch('candidatePackage'))
        assert_empty(operation.fetch('participants'))
        assert_equal([[:portal_state, 'workspace-codex@example-workspace.service']], host.events)
        assert_equal(source, File.realpath(host.instance_variable_get(:@profile)))
        assert_equal(marker, host.send(:load_registration_marker, entry))

        # The new host must reject this untouched launch marker even with a
        # current-policy predecessor and a syntactically equivalent invocation.
        host.define_singleton_method(:live_package_switch_contract?, DevWorkspaceHost::Host.instance_method(:live_package_switch_contract?))
        assert(host.send(:registration_restart_required?, [[entry, plan]], native))
      end
    end
  end

  def test_maintenance_child_environment_is_explicit_for_clean_detached_and_worker_callers
    %w[cli detached worker].each do |mode|
      with_maintenance_control_transport(JSON.generate('schema' => 1, 'status' => 'none')) do |host, record, _|
        entry = host.send(:registry).entries.first
        expected = host.send(:codex_home, entry)
        environment = host.instance_variable_get(:@env).reject { |key, _| key.include?('CODEX_HOME') || key == 'CODEX_SQLITE_HOME' }
        environment['CODEX_HOME'] = '/stock/home'
        environment['DEV_WORKSPACE_NAME'] = entry.fetch('name')
        environment['DEV_SESSION_WORKSPACE'] = entry.fetch('root')
        environment['DEV_SESSION_SLUG'] = 'saved-owner'
        environment['DEV_WORKSPACE_CLAIM_ID'] = 'saved-claim'
        host.instance_variable_set(:@env, environment)
        if mode == 'worker'
          identity = '11223344-1122-4122-8122-112233441122'
          directory = File.join(host.instance_variable_get(:@state), 'maintenance', identity)
          FileUtils.mkdir_p(directory)
          saved = environment.slice('DEV_WORKSPACE_NAME', 'DEV_SESSION_WORKSPACE', 'DEV_SESSION_SLUG', 'DEV_WORKSPACE_CLAIM_ID')
          File.write(File.join(directory, 'operation.json'), JSON.generate('operationId' => identity,
            'profile' => host.instance_variable_get(:@profile), 'services' => [],
            'preparation' => {'coordinationEnvironment' => saved}))
          host.instance_variable_set(:@env, environment.reject { |key, _| saved.key?(key) })
          request = {'action' => 'worker-claim', 'operationId' => identity, 'operation' => {'sourcePackage' => host.candidate}}
        else
          request = {'action' => 'active'}
        end
        if mode == 'detached'
          pid = fork { host.send(:maintenance_control, request); exit! 0 }
          assert Process.wait2(pid).last.success?
        else
          host.send(:maintenance_control, request)
        end
        actual = JSON.parse(File.read(record)).fetch('environment')
        %w[CODEX_HOME CODEX_SQLITE_HOME DEV_WORKSPACE_CODEX_HOME].each { |key| assert_equal expected, actual.fetch(key), mode }
        %w[DEV_WORKSPACE_NAME DEV_SESSION_WORKSPACE DEV_SESSION_SLUG DEV_WORKSPACE_CLAIM_ID].each do |key|
          assert_equal environment.fetch(key), actual.fetch(key), mode
        end
        host.instance_variable_set(:@env, environment.merge('DEV_WORKSPACE_CODEX_HOME' => '/wrong/workspace'))
        assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_control, request) }
      end
    end
  end

  def test_profile_status_from_background_services_with_multiple_workspaces
    with_maintenance_control_transport(JSON.generate('schema' => 1, 'status' => 'none')) do |host, record, _|
      first = host.send(:registry).entries.first
      second_root = make_workspace(File.dirname(first.fetch('root')), 'second-workspace')
      second = host.send(:registry).register(name: 'second', root: second_root,
        hostname: 'second.example.test', aliases: [], replace: false)
      environment = host.instance_variable_get(:@env).reject do |key, _|
        %w[DEV_WORKSPACE_NAME DEV_SESSION_WORKSPACE DEV_WORKSPACE_CODEX_HOME].include?(key)
      end
      host.instance_variable_set(:@env, environment)
      Dir.chdir(File.dirname(first.fetch('root'))) do
        %w[active status inspect startup-status].each do |action|
          host.send(:maintenance_control, {'action' => action})
          observed = JSON.parse(File.read(record))
          assert_equal first.fetch('root'), observed.fetch('argv')[observed.fetch('argv').index('--workspace') + 1]
          assert_equal host.send(:codex_home, first), observed.fetch('environment').fetch('DEV_WORKSPACE_CODEX_HOME')
        end
        host.send(:maintenance_control, {'action' => 'active'}, workspace: second_root)
        observed = JSON.parse(File.read(record))
        assert_equal host.send(:codex_home, second), observed.fetch('environment').fetch('DEV_WORKSPACE_CODEX_HOME')
        before = File.read(record)
        assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_control, {'action' => 'pause'}) }
        assert_equal before, File.read(record), 'ambiguous effect reached the controller'
      end
    end
  end

  def test_maintenance_environment_rejects_wrong_registry_claims_before_subprocess
    with_maintenance_control_transport(JSON.generate('schema' => 1, 'status' => 'none')) do |host, record, _|
      entry = host.send(:registry).entries.first
      environment = host.instance_variable_get(:@env)
      host.send(:maintenance_control, {'action' => 'active'})
      before = File.read(record)
      [environment.merge('DEV_WORKSPACE_NAME' => 'unknown'),
       environment.merge('DEV_SESSION_WORKSPACE' => '/wrong-root'),
       environment.merge('DEV_WORKSPACE_NAME' => entry.fetch('name'), 'DEV_SESSION_WORKSPACE' => '/wrong-root')].each do |claim|
        host.instance_variable_set(:@env, claim)
        assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_control, {'action' => 'active'}) }
        assert_equal before, File.read(record)
      end
      host.instance_variable_set(:@env, environment)
      service = {'workspace' => entry.fetch('root'), 'unit' => "workspace-codex@#{entry.fetch('name')}.service",
                 'socket' => host.send(:instance_runtime, entry).fetch(:codex)}
      %w[workspace unit socket].each do |field|
        request = {'action' => 'prepare', 'operation' => {'services' => [service.merge(field => '/wrong-identity')]}}
        assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_control, request) }
        assert_equal before, File.read(record)
      end
    end
  end

  def test_maintenance_service_home_does_not_replace_saved_coordination_owner
    with_maintenance_control_transport(JSON.generate('schema' => 1, 'status' => 'none')) do |host, record, _|
      first = host.send(:registry).entries.first
      second_root = File.join(File.dirname(first.fetch('root')), 'second-workspace')
      %w[repos work worktrees].each { |name| FileUtils.mkdir_p(File.join(second_root, name)) }
      host.send(:registry).register(name: 'second', root: second_root, hostname: 'second.example.test', aliases: [], replace: false)
      second = host.send(:registry).find('second')
      saved = {'DEV_WORKSPACE_NAME' => first.fetch('name'), 'DEV_SESSION_WORKSPACE' => first.fetch('root'),
               'DEV_SESSION_SLUG' => 'original-owner', 'DEV_WORKSPACE_CLAIM_ID' => 'original-claim'}
      operation = {'preparation' => {'coordinationEnvironment' => saved}, 'services' => [
        {'workspace' => second_root, 'unit' => 'workspace-codex@second.service',
         'socket' => host.send(:instance_runtime, second).fetch(:codex)}]}
      host.send(:maintenance_control, {'action' => 'prepare', 'operation' => operation}, workspace: second_root)
      actual = JSON.parse(File.read(record)).fetch('environment')
      assert_equal host.send(:codex_home, second), actual.fetch('DEV_WORKSPACE_CODEX_HOME')
      saved.each { |key, value| assert_equal value, actual.fetch(key) }
    end
  end

  def test_maintenance_inactive_target_lookup_keeps_exact_startup_grant_admission
    identity = '11223344-1122-4122-8122-112233441122'
    %w[root-and-name name-only].product([false, true]).each do |claim, mismatching|
      operation = {'schema' => 2, 'operationId' => identity, 'phase' => 'activating', 'activationIntent' => true}
      startup = {'pending' => true, 'operationId' => mismatching ? 'wrong-operation' : identity}
      response = JSON.generate('schema' => 1, 'status' => 'activating', 'operation' => operation, 'startup' => startup)
      with_maintenance_control_transport(response) do |host, record, _|
        first = host.send(:registry).entries.first
        second_root = make_workspace(File.dirname(first.fetch('root')), 'inactive-workspace')
        second = host.send(:registry).register(name: 'inactive', root: second_root,
          hostname: 'inactive.example.test', aliases: [], replace: false)
        saved = {'DEV_WORKSPACE_NAME' => first.fetch('name'), 'DEV_SESSION_SLUG' => 'original-owner'}
        saved['DEV_SESSION_WORKSPACE'] = first.fetch('root') if claim == 'root-and-name'
        host.instance_variable_set(:@env, host.instance_variable_get(:@env).merge(saved))
        operation['profile'] = host.instance_variable_get(:@profile)
        operation['preparation'] = {'coordinationEnvironment' => saved}
        operation['services'] = [{'workspace' => first.fetch('root'),
          'unit' => "workspace-codex@#{first.fetch('name')}.service",
          'socket' => host.send(:instance_runtime, first).fetch(:codex)}]
        directory = File.join(host.instance_variable_get(:@state), 'maintenance')
        FileUtils.mkdir_p(File.join(directory, identity))
        File.write(File.join(directory, identity, 'operation.json'), JSON.generate(operation))
        File.write(File.join(directory, 'active.json'), JSON.generate('schema' => 2,
          'operationId' => identity, 'profile' => operation.fetch('profile')))
        File.write(File.join(directory, 'startup.json'), JSON.generate(startup))
        File.symlink(host.candidate, operation.fetch('profile'))

        host.send(:maintenance_control, {'action' => 'active'}, workspace: second_root)
        observed = JSON.parse(File.read(record))
        assert_equal second_root, observed.fetch('argv')[observed.fetch('argv').index('--workspace') + 1]
        assert_equal host.send(:codex_home, second), observed.fetch('environment').fetch('DEV_WORKSPACE_CODEX_HOME')
        saved.each { |key, value| assert_equal value, observed.fetch('environment').fetch(key) }
        if mismatching
          assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_native_admission!, second) }
          refute_equal 'startup-launch', JSON.parse(File.read(record)).dig('request', 'action')
        else
          host.send(:maintenance_native_admission!, second)
          plan = Struct.new(:digest).new('exact-plan')
          host.send(:maintenance_native_startup, second, '/exact-native', plan)
          observed = JSON.parse(File.read(record))
          assert_equal 'startup-launch', observed.dig('request', 'action')
          assert_equal({'unit' => 'workspace-codex@inactive.service', 'workspace' => second_root,
            'native' => '/exact-native', 'argvDigest' => 'exact-plan'}, observed.dig('request', 'grant'))
          assert_equal host.send(:codex_home, second), observed.fetch('environment').fetch('DEV_WORKSPACE_CODEX_HOME')
          before = File.read(record)
          request = observed.fetch('request').merge('grant' => observed.dig('request', 'grant').merge('unit' => 'workspace-codex@foreign.service'))
          assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_control, request, workspace: second_root) }
          assert_equal before, File.read(record), 'mismatched grant reached the controller subprocess'
        end
        refute host.events.any? { |event| event.first == :command }, 'home lookup changed native services'
      end
    end
  end

  def test_maintenance_terminal_history_survives_source_and_owner_unregistration
    identity = '11223344-1122-4122-8122-112233441122'
    %w[complete cancelled].product([false, true]).each do |phase, removed_owner|
      operation = {'schema' => 2, 'operationId' => identity, 'phase' => phase}
      response = JSON.generate('schema' => 1, 'status' => phase, 'operation' => operation)
      with_maintenance_control_transport(response) do |host, record, _|
        first = host.send(:registry).entries.first
        second_root = make_workspace(File.dirname(first.fetch('root')), 'retired-workspace')
        second = host.send(:registry).register(name: 'retired', root: second_root,
          hostname: 'retired.example.test', aliases: [], replace: false)
        current = {'DEV_WORKSPACE_NAME' => first.fetch('name'), 'DEV_SESSION_WORKSPACE' => first.fetch('root')}
        host.instance_variable_set(:@env, host.instance_variable_get(:@env).merge(current))
        former = removed_owner ? second : first
        operation['preparation'] = {'coordinationEnvironment' => {'DEV_WORKSPACE_NAME' => former.fetch('name'),
          'DEV_SESSION_WORKSPACE' => former.fetch('root'), 'DEV_SESSION_SLUG' => 'historical-owner'}}
        operation['profile'] = host.instance_variable_get(:@profile)
        operation['services'] = [first, second].map do |entry|
          {'workspace' => entry.fetch('root'), 'unit' => "workspace-codex@#{entry.fetch('name')}.service",
           'socket' => host.send(:instance_runtime, entry).fetch(:codex)}
        end
        directory = File.join(host.instance_variable_get(:@state), 'maintenance')
        FileUtils.mkdir_p(File.join(directory, identity))
        journal = File.join(directory, identity, 'operation.json')
        pointer = File.join(directory, 'active.json')
        File.write(journal, JSON.generate(operation))
        File.write(pointer, JSON.generate('schema' => 2, 'operationId' => identity, 'profile' => operation.fetch('profile')))
        retained = [journal, pointer].to_h { |path| [path, File.binread(path)] }
        File.symlink(host.candidate, operation.fetch('profile'))

        # Use the normal unregister path, including its maintenance hold check.
        assert_equal 0, host.run('workspace-host', ['unregister', 'retired'])
        assert_nil host.send(:registry).find('retired')
        %w[active status inspect startup-status].each do |action|
          host.send(:maintenance_control, {'action' => action, 'operationId' => identity}, workspace: first.fetch('root'))
          observed = JSON.parse(File.read(record))
          assert_equal host.send(:codex_home, first), observed.fetch('environment').fetch('DEV_WORKSPACE_CODEX_HOME')
        end
        host.send(:maintenance_command, ['status', identity])
        host.send(:maintenance_native_admission!, first)
        refute host.send(:maintenance_completion_held?)
        retained.each { |path, bytes| assert_equal bytes, File.binread(path) }
        before = File.read(record)
        assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_control, {'action' => 'pause', 'operationId' => identity}) }
        assert_equal before, File.read(record), 'historical lookup relaxed live proof/effect selection'
      end
    end
  end

  def test_maintenance_control_refusal_retains_safe_request_correlation
    identity = '11223344-1122-4122-8122-112233441122'
    requests = [
      [{'action' => 'startup-finish', 'operationId' => identity}, 'startup-finish', identity],
      [{}, 'unknown', 'unknown'],
      [{'action' => "unsafe\nPRIVATE", 'operationId' => '../PRIVATE'}, 'unknown', 'unknown'],
      [{'action' => 'a' * 65, 'operationId' => 42}, 'unknown', 'unknown'],
      [{'action' => 42, 'operationId' => 'ABCDEF12-1122-4122-8122-112233441122'}, 'unknown', 'unknown']
    ]
    requests.each do |request, action, operation|
      response = {'schema' => 1, 'status' => 'refused', 'reason' => 'startup-grant-has-not-reached-native-launch'}
      with_maintenance_control_transport(JSON.generate(response)) do |host, record, witness|
        request['private'] = 'PRIVATE-BODY'
        error = assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_control, request) }
        assert_equal("maintenance control refused: #{response.fetch('reason')} (action=#{action} operation=#{operation})", error.message)
        %w[PRIVATE-BODY PRIVATE-STDERR PRIVATE-INVOCATION].each { |value| refute_includes(error.message, value) }
        sent = JSON.parse(File.read(record))
        assert_equal(request.merge('schema' => 1, 'invocation' => 'PRIVATE-INVOCATION'), sent.fetch('request'))
        assert_includes(sent.fetch('argv'), '--worker')
        assert_equal('retained evidence', File.read(witness))
        assert_empty(host.events)
      end
    end
  end

  def test_maintenance_control_transport_preserves_success_and_validation
    diagnostic = "delivery stage=rpc:thread/read thread= attempt= duration=1s failed=true\n"
    response = {'schema' => 1, 'status' => 'pending', 'startup' => {'pending' => true}}
    with_maintenance_control_transport(JSON.generate(response), diagnostics: diagnostic) do |host, _record, witness|
      assert_equal(response, host.send(:maintenance_control, {'action' => 'startup-status'}, worker: false))
      assert_empty(host.instance_variable_get(:@err).string)
      assert_equal('retained evidence', File.read(witness))
      assert_empty(host.events)
    end
    [[JSON.generate(response), 3, DevWorkspaceHost::Error, 'maintenance control failed'],
     ['not JSON', 0, JSON::ParserError, nil],
     ['{"schema":2,"status":"pending"}', 0, DevWorkspaceHost::Error, 'invalid response'],
     ['x' * (4 * 1024 * 1024 + 1), 0, DevWorkspaceHost::Error, 'exceeds bounds']].each do |output, status, type, message|
      with_maintenance_control_transport(output, status: status, diagnostics: diagnostic) do |host, _record, witness|
        error = assert_raises(type) { host.send(:maintenance_control, {'action' => 'startup-status'}) }
        assert_includes(error.message, message) if message
        refute_includes(error.message, 'PRIVATE-STDERR')
        assert_includes(host.instance_variable_get(:@err).string, 'stage=rpc:thread/read')
        assert_equal('retained evidence', File.read(witness))
        assert_empty(host.events)
      end
    end
  end

  def test_maintenance_control_diagnostics_keep_order_and_redact_untrusted_fields
    thread = '11223344-1122-4122-8122-112233441122'
    diagnostic = "2026/12/01 10:11:12 delivery stage=rpc:thread/read thread=#{thread} attempt= duration=251.5ms failed=true\n" \
                 "delivery stage=submission-transaction thread=PRIVATE-PROMPT attempt=PRIVATE-LEDGER duration=5s failed=true\n" \
                 "delivery stage=rpc:thread/queue/list thread= attempt= duration=12µs failed=false\n" \
                 "delivery stage=PRIVATE-OUTPUT thread= attempt= duration=1s failed=true\n" \
                 "delivery stage=rpc:thread/read thread= attempt= duration=PRIVATE-ERROR failed=true\n" \
                 "delivery stage=rpc:thread/read thread= attempt= duration=1s failed=true PRIVATE-TAIL\n" \
                 "\xFFPRIVATE-MALFORMED\n"
    response = JSON.generate('schema' => 1, 'status' => 'refused', 'reason' => 'deadline')
    with_maintenance_control_transport(response, diagnostics: diagnostic) do |host, record, witness|
      request = {'action' => 'prepare', 'private' => 'PRIVATE-REQUEST'}
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_control, request) }
      assert_equal('maintenance control refused: deadline (action=prepare operation=unknown)', error.message)
      safe = host.instance_variable_get(:@err).string
      assert_equal("maintenance control diagnostics truncated=false\n" \
                   "delivery stage=rpc:thread/read thread=#{thread} attempt=unknown duration=251.5ms failed=true\n" \
                   "delivery stage=submission-transaction thread=unknown attempt=unknown duration=5s failed=true\n" \
                   "delivery stage=rpc:thread/queue/list thread=unknown attempt=unknown duration=12µs failed=false\n", safe)
      refute_includes(safe, 'PRIVATE')
      assert_equal(request.merge('schema' => 1, 'invocation' => 'PRIVATE-INVOCATION'), JSON.parse(File.read(record)).fetch('request'))
      assert_equal('retained evidence', File.read(witness))
      assert_empty(host.events)
    end
  end

  def test_maintenance_control_first_cause_projection_is_fixed_and_bounded
    valid = "maintenance_monitor stage=native-archive-state cause=proof-refused substep=metadata-initial owner_elapsed_ms=5000 owner_remaining_ms=0 proof_elapsed_ms=1 proof_entry_remaining_ms=3000 proof_exit_remaining_ms=2999\n"
    diagnostic = valid + valid.sub('proof-refused', 'PRIVATE') + valid.sub('5000', '999999') + valid.sub('metadata-initial', 'PRIVATE') + valid.sub("\n", " PRIVATE\n")
    response = JSON.generate('schema' => 1, 'status' => 'refused', 'reason' => 'deadline')
    with_maintenance_control_transport(response, diagnostics: diagnostic) do |host, _, _|
      assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_control, {'action' => 'prepare'}) }
      assert_equal("maintenance control diagnostics truncated=false\n" + valid, host.instance_variable_get(:@err).string)
    end
  end

  def maintenance_budget_fixture
    values = DevWorkspaceHost::WorkspaceMaintenanceHost::MAINTENANCE_BUDGET_KEYS.to_h { |key| [key, '0'] }
    values.merge!('process' => '42', 'invocation' => '1', 'owner' => '2', 'selected_first' => 'true',
                  'stage' => 'native-bootstrap', 'cause' => 'deadline', 'substep' => 'unknown',
                  'proof_entry_remaining_ms' => '10', 'prefix_count' => '1', 'slowest_ordinal' => '1',
                  'first_proof_ordinal' => '2', 'total_count' => '3', 'observer_checks_ms' => '-1')
    "maintenance_monitor_budget #{values.map { |key, value| "#{key}=#{value}" }.join(' ')}\n"
  end

  def test_maintenance_budget_projection_rejects_malformed_and_retains_bounds
    valid = maintenance_budget_fixture
    malformed = [valid.sub('owner=2', 'owner=PRIVATE'), valid.sub('owner=2', 'owner=1000000000'),
                 valid.sub('prefix_count=1', 'prefix_count=-2'), valid.sub('cause=deadline', 'cause=PRIVATE'),
                 valid.sub('selected_first=true', 'selected_first=1'), valid.sub('owner=2', 'extra=2'),
                 valid.sub('owner=2', 'owner=02'), valid.sub('owner=2', 'owner=2 owner=2'),
                 valid.sub("\n", " PRIVATE\n"), valid.sub('process=42', 'process=42\t'),
                 valid.sub('proof_entry_remaining_ms=10', 'proof_entry_remaining_ms=600001'),
                 valid.sub('process=42', "process=#{'9' * 2100}")]
    response = JSON.generate('schema' => 1, 'status' => 'refused', 'reason' => 'deadline')
    with_maintenance_control_transport(response, diagnostics: valid + malformed.join) do |host, _, _|
      assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_control, {'action' => 'prepare'}) }
      assert_equal("maintenance control diagnostics truncated=false\n" + valid, host.instance_variable_get(:@err).string)
      assert_operator(valid.bytesize, :<, 2048)
    end
    with_maintenance_control_transport(response, diagnostics: valid * 1000) do |host, _, _|
      assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_control, {'action' => 'prepare'}) }
      safe = host.instance_variable_get(:@err).string
      assert_includes(safe, 'truncated=true')
      assert_operator(safe.bytesize, :<=, 16 * 1024 + 64)
    end
  end

  def test_maintenance_control_diagnostics_bound_and_drain_large_stderr_before_join
    diagnostic = "delivery stage=rpc:thread/read thread= attempt= duration=1s failed=true\n" \
                 + ('PRIVATE-STDERR' * 100_000) \
                 + "\ndelivery stage=submission-transaction thread= attempt= duration=9s failed=true\n"
    response = JSON.generate('schema' => 1, 'status' => 'refused', 'reason' => 'deadline')
    [diagnostic, "delivery stage=rpc:thread/read thread= attempt= duration=1s failed=true\n" * 1000].each do |stderr|
      with_maintenance_control_transport(response, diagnostics: stderr) do |host, _, _|
        # The child fills stderr before reading a request larger than a pipe.
        assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_control, {'action' => 'prepare', 'private' => 'PRIVATE-REQUEST' * 10_000}) }
        safe = host.instance_variable_get(:@err).string
        assert_includes(safe, 'diagnostics truncated=true')
        assert_includes(safe, 'stage=rpc:thread/read')
        refute_includes(safe, 'PRIVATE')
        refute_includes(safe, 'submission-transaction')
        assert_operator(safe.bytesize, :<=, 16 * 1024 + 64)
      end
    end
  end

  def test_candidate_maintenance_transport_keeps_forwarded_source_refusal_before_selection
    diagnostic = "delivery stage=rpc:thread/read thread= attempt= duration=5s failed=true\n" + maintenance_budget_fixture
    response = JSON.generate('schema' => 1, 'status' => 'refused', 'reason' => 'monitor-operation-unresolved')
    with_maintenance_control_transport(response, diagnostics: diagnostic, forwarded: true, transition: true) do |host, record, witness|
      profile = host.instance_variable_get(:@profile)
      selected = File.realpath(profile)
      contract = File.join(selected, 'share/workspace-portal/runtime-contract.json')
      File.write(contract, JSON.generate(JSON.parse(File.read(contract)).merge(
        'maintenanceStateSchema' => 2, 'maintenancePolicy' => 2, 'maintenanceHeldCompletionPolicy' => 1)))
      host.define_singleton_method(:codex_restart_required?) { |*, **| true }
      source = File.join(File.dirname(selected), 'source')
      before = host.events.length
      assert_equal(1, host.run('workspace-host', ['switch', '--source', source, '--from-candidate', '--enable-maintenance']))
      assert_equal(selected, File.realpath(profile))
      assert_includes(host.instance_variable_get(:@err).string, 'maintenance control refused: monitor-operation-unresolved')
      sent = JSON.parse(File.read(record))
      assert_equal(File.join(selected, 'bin/workspace-portal'), sent.fetch('source'))
      assert_equal('prepare', sent.fetch('request').fetch('action'))
      assert_equal(selected, sent.fetch('request').fetch('operation').fetch('sourcePackage'))
      assert_equal(host.candidate, sent.fetch('request').fetch('operation').fetch('candidatePackage'))
      assert_equal('PRIVATE-INVOCATION', sent.fetch('request').fetch('invocation'))
      assert_includes(sent.fetch('argv'), '--worker')
      assert_includes(host.instance_variable_get(:@err).string, 'stage=rpc:thread/read')
      assert_includes(host.instance_variable_get(:@err).string, maintenance_budget_fixture)
      assert_equal('retained evidence', File.read(witness))
      refute(host.events.drop(before).any? { |event| event.first == :profile_set || event.last.to_s.start_with?('workspace-maintenance@') })
    end
  end

  def test_held_target_admission_refuses_before_maintenance_effects
    [:absent, 0, 2, '1', 1.0, true, nil].each do |value|
      with_maintenance_transition_host do |host, paths, _|
        assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source), '--from-candidate']))
        host.define_singleton_method(:codex_restart_required?) { |*args, **kwargs| true }
        prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source), '--enable-maintenance'])
        contract_path = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
        contract = JSON.parse(File.read(contract_path))
        value == :absent ? contract.delete('maintenanceHeldCompletionPolicy') : contract['maintenanceHeldCompletionPolicy'] = value
        File.write(contract_path, JSON.generate(contract))
        effects = []
        host.define_singleton_method(:maintenance_control) { |*args, **| effects << args; raise 'maintenance effect before admission' }
        before = host.events.length
        assert_raises(DevWorkspaceHost::Error) { host.send(:prepare_profile, ['--source', paths.fetch(:source), '--enable-maintenance']) }
        assert_raises(DevWorkspaceHost::Error) { host.send(:start_maintenance_switch, prepared) }
        assert_raises(DevWorkspaceHost::Error) { host.send(:validate_candidate_preparation!, host.candidate, prepared: prepared) }
        assert_empty(effects)
        refute(host.events.drop(before).any? { |event| event.first == :profile_set || event.last.to_s.start_with?('workspace-maintenance@') })
        host.define_singleton_method(:maintenance_completion_held?) { true }
        host.define_singleton_method(:install_links) { |**| raise 'links before target admission' }
        timer = File.join(host.instance_variable_get(:@home), '.config/systemd/user/workspace-auto-archive@.timer')
        FileUtils.mkdir_p(File.dirname(timer))
        saved_timer = File.join(paths.fetch(:root), 'retained-auto-archive.timer')
        File.write(saved_timer, 'original timer')
        File.symlink(saved_timer, timer)
        before_activation = host.events.length
        error = with_inherited_activation_transition(host) do
          assert_raises(DevWorkspaceHost::Error) { host.send(:activate, []) }
        end
        assert_includes(error.message, 'maintenance target cannot keep completion held')
        assert(File.symlink?(timer), 'preflight refusal removed retained auto-archive timer')
        assert_equal(saved_timer, File.readlink(timer))
        refute(host.events.drop(before_activation).any? { |event| event.first == :command }, 'preflight refusal entered cleanup/service effects')
      end
    end
  end

  def test_maintenance_first_candidate_stage_keeps_reporting_three_and_busy_refusal
    with_maintenance_transition_host do |host, paths, predecessor|
      error = assert_raises(DevWorkspaceHost::Error) do
        host.send(:prepare_profile, ['--source', paths.fetch(:source), '--from-candidate', '--enable-maintenance'], from_candidate: true)
      end
      assert_includes(error.message, 'install bounded maintenance support')
      assert_equal(predecessor, File.realpath(host.instance_variable_get(:@profile)))

      host.busy = ['active native turn']
      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source), '--from-candidate']))
      assert_equal(predecessor, File.realpath(host.instance_variable_get(:@profile)))
      host.busy = []
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source), '--from-candidate']), host.instance_variable_get(:@err).string)
      assert_equal(host.candidate, File.realpath(host.instance_variable_get(:@profile)))
      entry = host.send(:registry).entries.first
      argv = host.send(:load_registration_marker, entry).fetch('launch').fetch('argv')
      assert_includes(argv, 'mcp_servers.team_reporting.enabled_tools=["report_to_lead","session_communication","monitor_operation"]')
      refute(argv.any? { |value| value.include?('workspace_maintenance') })
      refute_path_exists(File.join(host.instance_variable_get(:@state), 'maintenance'))
    end
  end

  def test_maintenance_same_package_enable_needs_no_mcp_restart
    with_maintenance_transition_host do |host, paths, _|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source), '--from-candidate']))
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source), '--enable-maintenance', '--pause-timeout', '7'])
      assert_equal(7, prepared.fetch('pauseTimeout'))
      refute(host.send(:maintenance_switch_required?, prepared))
      startup = {'enabled' => false, 'pending' => false}
      observed = []
      host.define_singleton_method(:maintenance_control) do |request, **|
        case request.fetch('action')
        when 'active' then {'status' => 'none'}
        when 'startup-status' then {'startup' => JSON.parse(JSON.generate(startup))}
        when 'startup-stage'
          startup.merge!(request.fetch('startup'), 'operationId' => request.fetch('operationId'), 'pending' => true)
          path = File.join(@state, 'maintenance/startup.json')
          FileUtils.mkdir_p(File.dirname(path))
          File.write(path, '{}')
          {'status' => 'pending'}
        when 'startup-authorize'
          startup.merge!(request.fetch('startup'))
          {'status' => 'pending'}
        when 'startup-reconcile' then {'status' => 'startup-reconciled'}
        when 'startup-observe-existing'
          observed << request.fetch('grant')
          raise 'missing exact marker digest' unless request.fetch('markerSHA256').match?(/\A[0-9a-f]{64}\z/)
          {'status' => 'startup-observed'}
        when 'startup-finish'
          raise 'unobserved grant' unless observed == startup.fetch('launchGrants')
          startup['pending'] = false
          startup['enabled'] = startup.fetch('targetEnabled')
          {'status' => 'enabled'}
        else raise "unexpected startup action #{request.fetch('action')}"
        end
      end
      host.define_singleton_method(:portal_service_state) do |_unit|
        {'ActiveState' => 'active', 'MainPID' => Process.pid.to_s, 'ControlPID' => '0'}
      end
      before = host.events.length
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source), '--enable-maintenance']), host.instance_variable_get(:@err).string)
      assert(startup.fetch('enabled'))
      refute(startup.fetch('pending'))
      assert_equal(1, observed.length)
      refute(host.events.drop(before).any? { |event| %i[sessions_quiesced consumers_restarted profile_set].include?(event.first) })
      assert_raises(DevWorkspaceHost::Error) { host.send(:prepare_profile, ['--source', paths.fetch(:source), '--pause-timeout', '0']) }
      assert_raises(OptionParser::InvalidArgument) { host.send(:prepare_profile, ['--source', paths.fetch(:source), '--pause-timeout', 'no']) }
    end
  end

  def test_maintenance_rejects_stale_source_token_and_claim_before_operation_effects
    with_maintenance_transition_host do |host, paths, _predecessor|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source), '--from-candidate']))
      host.define_singleton_method(:codex_restart_required?) { |*args, **kwargs| true }
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source), '--enable-maintenance'])
      requests = []
      host.define_singleton_method(:maintenance_control) { |request, **_options| requests << request; raise 'operation effect before admission' }
      [['profileToken', 'stale-token'], ['sourceIdentity', {}]].each do |key, value|
        error = assert_raises(DevWorkspaceHost::Error) { host.send(:start_maintenance_switch, prepared.merge(key => value)) }
        assert_includes(error.message, 'maintenance source changed')
      end
      host.define_singleton_method(:require_coordination_profile_claim!) do |_candidate|
        raise WorkspaceCoordination::Error.new('exact machine claim refused', 4)
      end
      error = assert_raises(WorkspaceCoordination::Error) { host.send(:start_maintenance_switch, prepared) }
      assert_includes(error.message, 'exact machine claim refused')
      assert_empty(requests)
      refute(host.events.any? { |event| event.last.to_s.start_with?('workspace-maintenance@') })
    end
  end

  def test_maintenance_registration_has_no_tool_dependency
    with_maintenance_transition_host do |host, paths, _|
      assert_equal(0,host.run('workspace-host',['switch','--source',paths.fetch(:source),'--from-candidate']))
      plans=host.send(:registration_plans,package:host.candidate)
      refute(plans.any? { |_,plan| plan.argv.any? { |value| value.include?('workspace_maintenance') } })
    end
  end

  def test_maintenance_startup_grants_include_registered_inactive_units_without_fake_sources
    [false, true].each do |all_inactive|
      with_maintenance_transition_host do |host, paths, _predecessor|
        assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source), '--from-candidate']))
        host.send(:registry).register(name: 'inactive-workspace', root: make_workspace(paths.fetch(:root), 'inactive-workspace'),
                                     hostname: 'inactive.workspace.example.test', aliases: [], replace: false)
        prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source), '--enable-maintenance'])
        host.define_singleton_method(:codex_restart_required?) { |*args, **kwargs| true }
        operation, grants = nil, nil
        host.define_singleton_method(:portal_service_state) do |unit|
          running = !all_inactive && unit == 'workspace-codex@example-workspace.service'
          {'ActiveState' => running ? 'active' : 'inactive', 'MainPID' => running ? Process.pid.to_s : '0', 'ControlPID' => '0'}
        end
        host.define_singleton_method(:maintenance_control) do |request, **_options|
          case request.fetch('action')
          when 'prepare'
            operation = request.fetch('operation').merge('phase' => 'complete')
            {'status' => 'prepared'}
          when 'inspect'
            {'operation' => operation}
          when 'startup-authorize'
            grants = request.fetch('startup').fetch('launchGrants')
            {'status' => 'authorized'}
          when 'startup-reconcile'
            {'status' => 'startup-reconciled'}
          else
            raise "unexpected startup action #{request.fetch('action')}"
          end
        end
        assert(host.send(:start_maintenance_switch, prepared))
        assert_equal(2, operation.fetch('schema'))
        assert_equal(all_inactive ? [] : ['workspace-codex@example-workspace.service'], operation.fetch('services').map { |source| source.fetch('unit') })
        host.define_singleton_method(:maintenance_startup_selection) do
          {'pending' => true, 'enabled' => false, 'operationId' => prepared.fetch('switchOperationId'), 'targetEnabled' => true}
        end
        host.send(:authorize_maintenance_startup, prepared)
        assert_equal(%w[workspace-codex@example-workspace.service workspace-codex@inactive-workspace.service], grants.map { |grant| grant.fetch('unit') })
        assert(grants.all? { |grant| grant.fetch('native') == prepared.fetch('candidateCodex') && !grant.fetch('argvDigest').empty? })
        assert(grants.none? { |grant| grant.key?('pid') || grant.key?('socketEpoch') })
      end
    end
  end

  def test_maintenance_switch_rechecks_operation_after_worker_exit
    cases = [
      [{'phase' => 'complete'}, nil],
      [{'phase' => 'cancelled'}, 'workspace maintenance cancelled before native cutover'],
      [{'phase' => 'cancelled', 'outcome' => 'source-recovered'}, 'workspace update was not applied; the selected source package was recovered'],
      [{'phase' => 'prepared'}, :recovery],
      [DevWorkspaceHost::Error.new('fresh inspection failed'), 'fresh inspection failed']
    ]
    %w[inactive failed deactivating].each do |service|
      cases.each do |fresh, expected_error|
        with_maintenance_switch_polling([{'phase' => 'prepared'}, fresh], [service]) do |host, prepared, observed|
          identity = prepared.fetch('switchOperationId')
          if expected_error
            error = assert_raises(DevWorkspaceHost::Error) { host.send(:start_maintenance_switch, prepared) }
            expected = expected_error == :recovery ? "workspace maintenance #{identity} requires maintenance recover; journal retained" : expected_error
            assert_equal(expected, error.message)
            assert_same(fresh, error) if fresh.is_a?(Exception)
          else
            assert(host.send(:start_maintenance_switch, prepared))
            assert_equal("workspace package: #{prepared.fetch('candidatePackage')}\n", host.instance_variable_get(:@out).string)
          end
          assert_equal([['prepare', identity], ['inspect', identity], ['inspect', identity]], observed.fetch(:requests))
          assert_equal([service], observed.fetch(:services))
          assert_empty(observed.fetch(:sleeps))
        end
      end
    end
  end

  def test_maintenance_switch_preserves_active_and_activating_polling
    with_maintenance_switch_polling([{'phase' => 'prepared'}, {'phase' => 'prepared'}, {'phase' => 'complete'}],
                                   %w[active activating]) do |host, prepared, observed|
      assert(host.send(:start_maintenance_switch, prepared))
      identity = prepared.fetch('switchOperationId')
      assert_equal([['prepare', identity]] + Array.new(3) { ['inspect', identity] }, observed.fetch(:requests))
      assert_equal(%w[active activating], observed.fetch(:services))
      assert_equal([1, 1], observed.fetch(:sleeps))
    end
  end

  def test_maintenance_owned_activation_waits_for_its_completion_not_generic_restart
    [false, true].each do |matching_marker|
      with_owned_maintenance_activation(matching_marker: matching_marker) do |host, operation, events, fixture|
        pending = host.send(:pending_codex_update)
        fixture[:after_activation] = lambda do
          assert_equal(pending, host.send(:pending_codex_update))
          assert(fixture.fetch(:startup).fetch('pending'))
          refute_includes(events, :continuation)
          refute_includes(events, :terminals_restored)
          refute_includes(events, :writers_restored)
        end
        host.send(:maintenance_worker_command, [operation.fetch('operationId')])
        assert_equal('complete', operation.fetch('phase'))
        assert_nil(host.send(:pending_codex_update))
        refute(fixture.fetch(:startup).fetch('pending'))
        %i[native_started activation_returned socket_ready registration_verified startup_ready startup_finished destination_ready continuation terminals_restored writers_restored].each_cons(2) do |first, second|
          assert_operator(events.index(first), :<, events.index(second), "#{first} before #{second}")
        end
        assert_equal(operation.fetch('operationId'), fixture.fetch(:environment).fetch('DEV_WORKSPACE_MAINTENANCE_ACTIVATION'))
        assert_equal('1', fixture.fetch(:environment).fetch('DEV_WORKSPACE_ACTIVATION'))
        assert_empty(fixture.fetch(:forbidden))
      end
    end
  end

  def test_maintenance_owned_activation_completion_refusals_never_resume
    %i[marker startup profile pending destination].each do |failure|
      with_owned_maintenance_activation(failure: failure) do |host, operation, events, fixture|
        error = assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_worker_command, [operation.fetch('operationId')]) }
        assert_match(/markers do not match|readiness remains unproved|completion was superseded|pending target for Codex reconciliation has changed|destination native service/, error.message)
        assert_equal('recovery-required', operation.fetch('phase'))
        refute_includes(events, :continuation)
        refute_includes(events, :terminals_restored)
        refute_includes(events, :writers_restored)
        refute_includes(events, :destination_ready)
        assert_empty(fixture.fetch(:forbidden))
      end
    end
  end

  def test_maintenance_owned_activation_authority_refuses_before_effects
    mutations = {
      missing_owner: ->(f, o, e) { e.delete('DEV_WORKSPACE_MAINTENANCE_ACTIVATION') },
      wrong_owner: ->(f, o, e) { e['DEV_WORKSPACE_MAINTENANCE_ACTIVATION'] = 'foreign' },
      private_activation: ->(f, o, e) { e.delete('DEV_WORKSPACE_ACTIVATION') },
      startup_owner: ->(f, o, e) { f.fetch(:startup)['operationId'] = 'foreign' },
      missing_selection: ->(f, o, e) { f.fetch(:startup).replace('pending' => false, 'enabled' => false) },
      target: ->(f, o, e) { o['activationPackage'] = '/foreign-target' },
      startup_target: ->(f, o, e) { f.fetch(:startup)['candidatePackage'] = '/foreign-target' },
      token: ->(f, o, e) { f.fetch(:startup)['authorizedProfileToken'] = 'stale' },
      source_token: ->(f, o, e) { f.fetch(:startup)['sourceProfileToken'] = 'stale' },
      profile: ->(f, o, e) { o['profile'] = '/foreign-profile' },
      phase: ->(f, o, e) { o['phase'] = 'stopping-native' },
      cutover: ->(f, o, e) { o['cutoverIntent'] = false },
      source_stop: ->(f, o, e) { o['sourcesStopped'] = false },
      activation_intent: ->(f, o, e) { o['activationIntent'] = false }
    }
    mutations.each do |name, mutate|
      with_owned_maintenance_activation do |host, operation, events, fixture|
        fixture[:mutate_environment] = ->(environment) { mutate.call(fixture, operation, environment) }
        pending = host.send(:pending_codex_update)
        token = host.send(:profile_link_token)
        error = assert_raises(DevWorkspaceHost::Error, name.to_s) { fixture.fetch(:activate).call }
        assert_match(/owning activation|activation is private|maintenance must finish or recover/, error.message, name.to_s)
        assert_equal(pending, host.send(:pending_codex_update), name.to_s)
        assert_equal(token, host.send(:profile_link_token), name.to_s)
        assert_equal(fixture.fetch(:grant_before_invocation), fixture.fetch(:startup), name.to_s)
        assert_empty(fixture.fetch(:candidate).events, name.to_s)
        refute_includes(events, :native_started)
      end
    end
  end

  def test_maintenance_owned_activation_accepts_completed_retry_and_admitted_source_recovery
    [[true, false], [false, true], [true, true]].each do |completed, source_recovered|
      with_owned_maintenance_activation(completed: completed, source_recovered: source_recovered) do |host, operation, events, fixture|
        host.send(:maintenance_worker_command, [operation.fetch('operationId')])
        assert_equal(source_recovered ? 'cancelled' : 'complete', operation.fetch('phase'))
        assert_equal(operation.fetch('activationPackage'), fixture.fetch(:startup).fetch('candidatePackage'))
        if source_recovered
          assert_equal(operation.fetch('sourcePackage'), operation.fetch('activationPackage'))
          refute_equal(operation.fetch('candidatePackage'), operation.fetch('activationPackage'))
        end
        assert_equal(completed ? 0 : 1, events.count(:startup_finished))
        assert_includes(events, :destination_ready)
        assert_empty(fixture.fetch(:forbidden))
      end
    end
  end

  def test_ordinary_startup_selection_does_not_hold_portals_without_an_operation
    with_transition_host do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      directory = File.join(host.instance_variable_get(:@state), 'maintenance')
      FileUtils.mkdir_p(directory)
      File.write(File.join(directory, 'startup.json'), '{}')
      host.define_singleton_method(:require_compatible_maintenance!) { |*| }
      host.define_singleton_method(:maintenance_control) { |_request, **| {'status' => 'none'} }
      host.define_singleton_method(:maintenance_startup_selection) { {'pending' => true, 'enabled' => false} }
      host.define_singleton_method(:maintenance_activation_target!) { |**| false }
      host.define_singleton_method(:configure_user_services) { |defer_portals:| events << [:configured_deferred, defer_portals] }
      host.define_singleton_method(:codex_restart_required?) { |*args, **kwargs| true }
      host.define_singleton_method(:reconcile_codex_update) { |**| true }
      host.events.clear
      host.send(:write_pending_codex_update, host.candidate, File.realpath(host.send(:active_codex)), host.send(:registration_plans))
      host.send(:with_transition_lock) { host.send(:activate, []) }
      assert_includes(host.events, [:command, 'systemctl', '--user', 'start', 'workspace-portal@example-workspace.service'])
    end
  end

  def test_snajpagent_inventory_startup_recovery_checks_before_effects_and_retirement
    with_transition_host do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      selected = host.candidate
      token = host.send(:profile_link_token)
      native = File.realpath(host.send(:active_codex))
      plans = host.send(:registration_plans, package: selected)
      identity = '12345678-1234-4234-8234-123456789012'
      selection = {'operationId' => identity, 'candidatePackage' => selected, 'targetEnabled' => true,
                   'sourceProfileToken' => token, 'authorizedProfileToken' => token,
                   'enabled' => false, 'pending' => true, 'launchGrants' => host.send(:startup_grants, plans, native)}
      host.send(:write_pending_codex_update, selected, native, plans)
      pending_path = host.send(:pending_codex_file)
      bytes = File.binread(pending_path)
      calls = []
      host.define_singleton_method(:maintenance_startup_selection) { selection }
      host.define_singleton_method(:portal_service_state) { |_| {'ActiveState' => 'active', 'MainPID' => '100'} }
      host.define_singleton_method(:maintenance_control) do |request, **|
        action = request.fetch('action')
        calls << action
        case action
        when 'startup-observe-existing' then {'status' => 'startup-observed'}
        when 'startup-reconcile' then {'status' => 'startup-reconciled'}
        when 'startup-finish' then {'status' => 'startup-finished'}
        else raise "unexpected fixture request #{action}"
        end
      end
      test = self
      absent = '{"version":1,"disposition":"absent","phases":[]}'
      unknown = '{"version":1,"disposition":"unknown","phases":[],"reason":"unverified"}'
      late_residue = false
      host.define_singleton_method(:configure_auto_archive_services) do |package:|
        calls << 'configure-timers'
        test.write_snajpagent_inventory_fixture(package, unknown) if late_residue
      end
      args = ['maintenance', 'recover-startup', identity, '--source', paths.fetch(:source)]

      write_snajpagent_inventory_fixture(selected, unknown)
      assert_equal(1, host.run('workspace-host', args.dup))
      assert_empty(calls)
      assert_equal(bytes, File.binread(pending_path))

      write_snajpagent_inventory_fixture(selected, absent)
      late_residue = true
      assert_equal(1, host.run('workspace-host', args.dup))
      assert_equal(%w[startup-observe-existing startup-reconcile configure-timers], calls)
      assert_equal(bytes, File.binread(pending_path))
      assert_equal(token, host.send(:profile_link_token))

      write_snajpagent_inventory_fixture(selected, absent)
      late_residue = false
      calls.clear
      assert_equal(0, host.run('workspace-host', args.dup), host.instance_variable_get(:@err).string)
      assert_equal(%w[startup-observe-existing startup-reconcile configure-timers startup-finish], calls)
      refute(File.exist?(pending_path))
    end
  end

  def test_maintenance_reconciliation_refuses_mismatched_registration_before_effects
    [false, true].each do |defer_busy|
      with_transition_host do |host, paths|
        assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
        host.events.clear
        host.define_singleton_method(:maintenance_completion_held?) { true }
        host.define_singleton_method(:codex_restart_required?) { |*args, **kwargs| true }
        pending = host.send(:pending_codex_update)
        directory = File.join(host.instance_variable_get(:@state), 'maintenance')
        FileUtils.mkdir_p(directory)
        grant = File.join(directory, 'startup.json')
        File.write(grant, '{"owned":"unchanged-grant-evidence"}')
        error = assert_raises(DevWorkspaceHost::Error) { host.send(:reconcile_codex_update, defer_busy: defer_busy) }
        assert_includes(error.message, 'owning maintenance recover')
        if pending.nil?
          assert_nil(host.send(:pending_codex_update))
        else
          assert_equal(pending, host.send(:pending_codex_update))
        end
        assert_equal('{"owned":"unchanged-grant-evidence"}', File.read(grant))
        assert_empty(host.events)
      end
    end
  end

  def test_maintenance_reconciliation_matching_registration_keeps_owned_pending
    [false, true].each do |defer_busy|
      with_transition_host do |host, paths|
        assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
        host.define_singleton_method(:maintenance_completion_held?) { true }
        plans = host.send(:registration_plans)
        host.send(:write_pending_codex_update, host.candidate, File.realpath(host.send(:active_codex)), plans)
        host.events.clear
        pending = File.binread(host.send(:pending_codex_file))
        error = assert_raises(DevWorkspaceHost::Error) do
          host.send(:with_transition_lock) { host.send(:reconcile_codex_update, defer_busy: defer_busy) }
        end
        assert_includes(error.message, 'owning maintenance recover')
        assert_equal(pending, File.binread(host.send(:pending_codex_file)))
        assert_empty(host.events)
      end
    end
  end

  def test_maintenance_worker_restart_routes_to_retained_source_before_claim
    with_maintenance_worker do |host, operation, events|
      owner = File.join(host.instance_variable_get(:@state), 'retained-owner')
      FileUtils.mkdir_p(owner)
      operation['sourcePackage'] = owner
      dispatched = nil
      host.define_singleton_method(:exec) do |*args|
        dispatched = args
        raise DevWorkspaceHost::Error, 'owner dispatch boundary'
      end
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_worker_command, [operation.fetch('operationId')]) }
      assert_equal('owner dispatch boundary', error.message)
      assert_equal([File.join(owner, 'bin/workspace-host'), 'maintenance-worker', operation.fetch('operationId')], dispatched.drop(1))
      refute_includes(events, :wait)
      refute_includes(events, :profile)
    end
  end

  def test_maintenance_all_inactive_worker_completes_without_source_drain
    with_maintenance_worker do |host, operation, events|
      operation['services'] = []
      operation['sourcesStopped'] = false
      host.send(:maintenance_worker_command, [operation.fetch('operationId')])
      assert_equal('complete', operation.fetch('phase'))
      assert_includes(events, :native_stop)
      assert_includes(events, :successful_exit)
      assert_includes(events, :profile)
      assert(operation.fetch('restoration').fetch('completed'))
    end
  end

  def test_maintenance_worker_awaits_without_exclusion_and_admits_activation_after_exit
    with_maintenance_worker do |host, operation, events|
      host.send(:maintenance_worker_command, [operation.fetch('operationId')])
      assert_equal('complete', operation.fetch('phase'))
      assert_operator(events.index(:wait), :<, events.index(:writers_joined))
      assert_operator(events.index(:writers_joined), :<, events.index(:native_stop))
      assert_operator(events.index(:successful_exit), :<, events.index(:activation_intent))
      assert_operator(events.index(:activation_intent), :<, events.index(:profile))
      assert_operator(events.index(:ready), :<, events.index(:continuation))
      assert_operator(events.index(:continuation), :<, events.rindex(:terminals_restored))
    end
  end

  def test_maintenance_worker_rechecks_claim_after_readiness_before_draining
    valid = true
    after_ready = ->(_host, _paths, _operation) { valid = false }
    with_maintenance_worker(after_ready: after_ready) do |host, operation, events|
      host.define_singleton_method(:require_coordination_profile_claim!) do |_candidate|
        raise WorkspaceCoordination::Error.new('original claim is no longer held', 4) unless valid
      end
      error = assert_raises(WorkspaceCoordination::Error) do
        host.send(:maintenance_worker_command, [operation.fetch('operationId')])
      end
      assert_includes(error.message, 'original claim is no longer held')
      assert_includes(events, :wait)
      assert_empty(events & %i[observer_drain writers_joined terminals_quiesced native_stop activation_intent profile])
    end
  end

  def test_maintenance_worker_rechecks_prepared_inputs_after_readiness_before_draining
    %i[source registry registration].each do |change|
      after_ready = lambda do |host, paths, _operation|
        case change
        when :source
          File.write(File.join(paths.fetch(:source), 'changed.nix'), '{ changed = true; }')
        when :registry
          host.send(:registry).register(name: 'new-workspace', root: make_workspace(paths.fetch(:root), 'new-workspace'),
                                       hostname: 'new.workspace.example.test', aliases: [], replace: false)
        when :registration
          host.registration_digest = 'b' * 64
        end
      end
      with_maintenance_worker(after_ready: after_ready) do |host, operation, events|
        error = assert_raises(DevWorkspaceHost::Error) do
          host.send(:maintenance_worker_command, [operation.fetch('operationId')])
        end
        assert_match(/source changed|registry changed|registration changed/, error.message)
        assert_includes(events, :wait)
        assert_empty(events & %i[observer_drain writers_joined terminals_quiesced native_stop activation_intent profile])
      end
    end
  end

  def test_maintenance_cancel_before_shutdown_restores_only_owned_state
    with_maintenance_worker(cancel: true) do |host, operation, events|
      host.send(:maintenance_worker_command, [operation.fetch('operationId')])
      assert_equal('cancelled', operation.fetch('phase'))
      refute_includes(events, :native_stop)
      refute_includes(events, :profile)
      assert_equal(2, events.count(:exclusion))
      assert_includes(events, :terminals_restored)
    end
  end

  def test_restoration_failures_and_worker_loss_retry_owned_tail_before_terminal
    [:terminal, :portal, :before_finalize].each do |fault|
      [false, true].each do |cancel|
        with_maintenance_worker(cancel: cancel, fault: fault) do |host, operation, events|
          assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_worker_command, [operation.fetch('operationId')]) }
          refute_includes(%w[complete cancelled], operation.fetch('phase'))
          refute(operation.fetch('restoration').fetch('completed'))
          profiles = events.count(:profile)
          continuations = events.count(:continuation)
          drains = events.count(:native_stop)
          host.send(:maintenance_worker_command, [operation.fetch('operationId')])
          assert_equal(cancel ? 'cancelled' : 'complete', operation.fetch('phase'))
          assert(operation.fetch('restoration').fetch('completed'))
          assert_equal(profiles, events.count(:profile))
          assert_equal(continuations, events.count(:continuation))
          assert_equal(drains, events.count(:native_stop))
        end
      end
    end
  end

  def test_source_recovered_outcome_waits_for_owned_restoration
    with_maintenance_worker(source_recovered: true, fault: :before_finalize) do |host, operation, events|
      assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_worker_command, [operation.fetch('operationId')]) }
      assert_equal('recovery-required', operation.fetch('phase'))
      host.send(:maintenance_worker_command, [operation.fetch('operationId')])
      assert_equal('cancelled', operation.fetch('phase'))
      assert_equal('source-recovered', operation.fetch('outcome'))
      assert_equal(1, events.count(:continuation))
      assert(operation.fetch('restoration').fetch('completed'))
    end
  end

  def test_maintenance_shutdown_and_activation_failures_never_resume
    %i[stop shutdown activation].each do |fault|
      with_maintenance_worker do |host, operation, events|
        if fault == :stop
          original = host.method(:system!)
          host.define_singleton_method(:system!) do |*argv|
            raise DevWorkspaceHost::Error, 'owned service stop failed' if argv[0, 3] == ['systemctl', '--user', 'stop']
            original.call(*argv)
          end
          host.define_singleton_method(:maintenance_verify_source_exit!) { |_| raise DevWorkspaceHost::Error, 'stop outcome unproved' }
        elsif fault == :shutdown
          host.define_singleton_method(:maintenance_verify_source_exit!) { |_| raise DevWorkspaceHost::Error, 'source processes remain' }
        else
          host.define_singleton_method(:complete_candidate_activation) { |_| raise DevWorkspaceHost::Error, 'activation failed' }
        end
        assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_worker_command, [operation.fetch('operationId')]) }
        assert_equal('recovery-required', operation.fetch('phase'))
        refute_includes(events, :continuation)
        refute_includes(events, :terminals_restored)
        refute_includes(events, :writers_restored)
      end
    end
  end

  private

  def with_source_checkpoint_worker(scenario, refuse: false)
    recovered = %i[gap partial].include?(scenario)
    with_maintenance_worker(source_recovered: recovered) do |host, operation, events|
      sources = {operation.fetch('services').first.fetch('unit') => !recovered}
      if scenario == :partial
        second = operation.fetch('services').first.merge('unit' => 'workspace-codex@second.service')
        operation.fetch('services') << second
        sources[second.fetch('unit')] = true
      end
      live = sources.dup
      operation['cutoverIntent'] = recovered
      operation['fixtureRefusal'] = refuse
      if recovered
        target = make_package(File.dirname(operation.fetch('sourcePackage')), 'unselected-target')
        operation.fetch('preparation')['candidatePackage'] = target
        operation['candidatePackage'] = target
      end
      control = host.method(:maintenance_control)
      host.define_singleton_method(:maintenance_control) do |request, **options|
        if request.fetch('action') == 'source-current' && request['unit']
          raise DevWorkspaceHost::Error, 'source proof uncertain' if operation['fixtureRefusal']
          raise 'source classification before stop admission' unless operation.fetch('cutoverIntent')
          unit = request.fetch('unit')
          raise 'foreign source service' unless live.key?(unit)
          events << [:source_proof, unit]
          {'status' => live.fetch(unit) ? 'source-current' : 'source-stopped'}
        else
          result = control.call(request, **options)
          events << :source_checkpoint if request.fetch('action') == 'sources-stopped'
          result
        end
      end
      validate = host.method(:validate_candidate_preparation!)
      host.define_singleton_method(:validate_candidate_preparation!) do |candidate, **options|
        if recovered && !operation.fetch('sourcesStopped', false)
          raise DevWorkspaceHost::Error, 'validation consulted absent native before stop checkpoint'
        end
        events << :full_validation
        validate.call(candidate, **options)
      end
      host.singleton_class.remove_method(:maintenance_verify_source_exit!)
      host.define_singleton_method(:capture!) { |*argv| raise "unexpected native query: #{argv.inspect}" }
      system = host.method(:system!)
      host.define_singleton_method(:system!) do |*argv|
        if argv[0, 3] == ['systemctl', '--user', 'stop'] && live.key?(argv[3])
          raise 'stopped source was stopped again' unless live.fetch(argv[3])
          events << [:service_stop, argv[3]]
          live[argv[3]] = false
          raise DevWorkspaceHost::Error, 'systemd stop returned failure after forced exit' if scenario == :forced_return
        else
          system.call(*argv)
        end
      end
      activate = host.method(:activate_candidate)
      host.define_singleton_method(:activate_candidate) do |candidate, **options|
        events << [:activation_package, candidate]
        activate.call(candidate, **options)
      end
      yield host, operation, events, sources
    end
  end

  def with_maintenance_switch_polling(snapshots, services)
    with_maintenance_transition_host do |host, paths, _|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source), '--from-candidate']))
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source), '--enable-maintenance'])
      host.define_singleton_method(:codex_restart_required?) { |*args, **kwargs| true }
      observed = {requests: [], services: [], sleeps: []}
      operation = nil
      host.define_singleton_method(:maintenance_control) do |request, **|
        observed.fetch(:requests) << [request.fetch('action'), request.fetch('operationId')]
        case request.fetch('action')
        when 'prepare'
          operation = request.fetch('operation')
          {'status' => 'prepared'}
        when 'inspect'
          raise 'unexpected extra inspection' if snapshots.empty?
          snapshot = snapshots.shift
          raise snapshot if snapshot.is_a?(Exception)
          {'operation' => operation.merge(snapshot)}
        else
          raise "unexpected maintenance action #{request.fetch('action')}"
        end
      end
      unit = "workspace-maintenance@#{prepared.fetch('switchOperationId')}.service"
      host.define_singleton_method(:capture!) do |*argv|
        raise "unexpected command #{argv.inspect}" unless argv == ['systemctl', '--user', 'show', unit, '--property=ActiveState', '--value']
        raise 'unexpected extra service observation' if services.empty?
        state = services.shift
        observed.fetch(:services) << state
        "#{state}\n"
      end
      host.define_singleton_method(:sleep) { |seconds| observed.fetch(:sleeps) << seconds }
      host.instance_variable_get(:@out).truncate(0)
      host.instance_variable_get(:@out).rewind
      before = host.events.length
      yield host, prepared, observed
      assert_equal([[:portal_state, 'workspace-codex@example-workspace.service'],
                    [:command, 'systemctl', '--user', 'start', '--no-block', unit]], host.events.drop(before))
      assert_empty(snapshots)
      assert_empty(services)
    end
  end

  def with_maintenance_control_transport(output, status: 0, diagnostics: 'PRIVATE-STDERR is not JSON', forwarded: false, transition: false)
    fixture = transition ? method(:with_maintenance_transition_host) : method(:with_transition_host)
    fixture.call do |host, paths|
      host.executing_package = host.candidate
      host.instance_variable_set(:@env, host.instance_variable_get(:@env).merge('INVOCATION_ID' => 'PRIVATE-INVOCATION'))
      record = File.join(paths.fetch(:root), 'request.json')
      witness = File.join(paths.fetch(:root), 'retained-evidence')
      File.write(witness, 'retained evidence')
      helper = File.join(host.candidate, 'bin/workspace-portal')
      source = forwarded ? File.join(File.realpath(host.instance_variable_get(:@profile)), 'bin/workspace-portal') : helper
      inventory_reply = <<~RUBY
        if ARGV.first(2) == %w[snajpagent-runtime retained-inventory]
          puts '{"version":1,"disposition":"absent","phases":[]}'
          exit
        end
      RUBY
      File.write(source, <<~RUBY)
        #!#{RbConfig.ruby}
        require 'json'
        #{inventory_reply}
        if ARGV.first == 'pi-team-preflight'
          puts JSON.generate('schema' => 1, 'required' => false, 'sessions' => [])
          exit
        end
        STDERR.write(#{diagnostics.dump})
        File.write(#{record.dump}, JSON.generate('request' => JSON.parse(STDIN.read), 'argv' => ARGV, 'source' => __FILE__, 'pid' => Process.pid, 'environment' => ENV.to_h.select { |key, _| %w[CODEX_HOME CODEX_SQLITE_HOME DEV_WORKSPACE_CODEX_HOME DEV_WORKSPACE_NAME DEV_SESSION_WORKSPACE DEV_SESSION_SLUG DEV_WORKSPACE_CLAIM_ID INVOCATION_ID].include?(key) }))
        STDOUT.write(#{output.dump})
        exit #{status}
      RUBY
      File.chmod(0o755, source)
      if forwarded
        File.write(helper, "#!#{RbConfig.ruby}\n#{inventory_reply}exec(#{source.dump}, *ARGV)\n")
        File.chmod(0o755, helper)
      end
      yield host, record, witness
      pid = JSON.parse(File.read(record)).fetch('pid')
      assert_raises(Errno::ECHILD) { Process.waitpid(pid, Process::WNOHANG) }
    end
  end

  def maintenance_test_argv(package, state, workspace, profile, policy, enabled)
    tools = ['report_to_lead']
    tools << 'session_communication' if policy >= 2
    tools << 'monitor_operation' if [3, 4].include?(policy)
    values = [
      ['team_reporting.command', File.join(package, 'bin/workspace-portal')],
      ['team_reporting.args', ['team-mcp', '--user-state-root', state, '--workspace', workspace, '--host-profile', profile]],
      ['team_reporting.required', true], ['team_reporting.enabled_tools', tools],
      ['team_reporting.tools.report_to_lead.approval_mode', 'approve']
    ]
    values << ['team_reporting.tools.session_communication.approval_mode', 'approve'] if policy >= 2
    values << ['team_reporting.tools.monitor_operation.approval_mode', 'approve'] if [3, 4].include?(policy)
    values.flat_map { |key, value| ['-c', "mcp_servers.#{key}=#{JSON.generate(value)}"] }
  end

  def with_maintenance_transition_host
    with_transition_host do |host, paths|
      predecessor = host.candidate
      path = File.join(predecessor, 'share/workspace-portal/runtime-contract.json')
      File.write(path, JSON.generate(JSON.parse(File.read(path)).merge('workspaceReportingPolicy' => 2)))
      builder = method(:maintenance_test_argv)
      host.define_singleton_method(:registration_plan_for) do |entry, package: package_root|
        policy = JSON.parse(File.read(File.join(package, 'share/workspace-portal/runtime-contract.json'))).fetch('workspaceReportingPolicy')
        argv = builder.call(package, @state, entry.fetch('root'), @profile, policy, maintenance_registration_target)
        DevWorkspaceHost::RegistrationPlan.new(package_root: package, argv: argv,
          digest: Digest::SHA256.hexdigest(JSON.generate(argv)), policy: 1, required_native_child_threads: 0, states: [])
      end
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      host.candidate = make_package(paths.fetch(:root), 'maintenance-final')
      path = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      File.write(path, JSON.generate(JSON.parse(File.read(path)).merge('workspaceReportingPolicy' => 3,
        'maintenanceStateSchema' => 2, 'maintenancePolicy' => 2, 'maintenanceHeldCompletionPolicy' => 1)))
      host.executing_package = host.candidate
      yield host, paths, predecessor
    end
  end

  # Exercise candidate dispatch with its actual environment, and keep only
  # external controller/systemd observations local to this composition fixture.
  def with_owned_maintenance_activation(matching_marker: false, completed: false, source_recovered: false, failure: nil)
    with_maintenance_worker(source_recovered: source_recovered) do |host, operation, events|
      runtime = Dir.mktmpdir('ma-', '/tmp')
      host.instance_variable_set(:@runtime, runtime)
      host.instance_variable_set(:@env, host.instance_variable_get(:@env).merge('DEV_WORKSPACES_RUNTIME_DIR' => runtime))
      startup_path = File.join(host.instance_variable_get(:@state), 'maintenance', 'startup.json')
      selected = host.candidate
      operation.merge!('phase' => 'activating', 'cutoverIntent' => true, 'sourcesStopped' => true,
                       'activationIntent' => true, 'activationPackage' => selected, 'candidatePackage' => selected)
      operation['candidatePackage'] = make_package(File.dirname(selected), 'unselected-original-candidate') if source_recovered
      startup = {'pending' => !completed, 'enabled' => completed, 'targetEnabled' => true,
                 'operationId' => operation.fetch('operationId'), 'candidatePackage' => selected,
                 'sourceProfileToken' => operation.fetch('sourceProfileToken'),
                 'authorizedProfileToken' => host.send(:profile_link_token)}
      File.write(startup_path, JSON.generate(startup))
      host.instance_variable_set(:@maintenance_operation, operation.fetch('operationId'))
      plans = host.send(:registration_plans, package: selected)
      native = File.realpath(host.send(:active_codex))
      host.send(:write_pending_codex_update, selected, native, plans)
      plans.each { |entry, plan| host.send(:write_registration_marker, entry, native, plan) } if matching_marker
      fixture = {startup: startup, forbidden: []}
      sockets = []
      original_control = host.method(:maintenance_control)
      control = lambda do |request, **options|
        case request.fetch('action')
        when 'active', 'inspect'
          {'status' => operation.fetch('phase'), 'operation' => JSON.parse(JSON.generate(operation))}
        when 'startup-status'
          {'startup' => JSON.parse(JSON.generate(startup))}
        when 'startup-reconcile'
          events << :startup_ready
          {'status' => failure == :startup ? 'retry-wait' : 'startup-reconciled'}
        when 'startup-finish'
          events << :startup_finished
          startup['pending'] = false
          startup['enabled'] = startup.fetch('targetEnabled')
          {'status' => 'startup-finished'}
        when 'destination-ready'
          events << :destination_ready
          {'status' => 'destination-ready'}
        else
          original_control.call(request, **options)
        end
      end
      host.define_singleton_method(:maintenance_control, &control)
      host.define_singleton_method(:system_env!) do |environment, command, *arguments, pass_fds: []|
        raise 'unexpected candidate invocation' unless command == File.join(selected, 'bin/workspace-host') && arguments == ['_activate']
        fixture[:mutate_environment]&.call(environment)
        fixture[:environment] = environment.dup
        fixture[:grant_before_invocation] = JSON.parse(JSON.generate(startup))
        candidate = TransitionHost.new(candidate: selected, busy: [], env: environment, out: StringIO.new, err: StringIO.new)
        fixture[:candidate] = candidate
        candidate.define_singleton_method(:maintenance_control, &control)
        configure = DevWorkspaceHost::Host.instance_method(:configure_user_services).bind(candidate)
        candidate.define_singleton_method(:configure_user_services) { |**options| configure.call(**options) }
        system = candidate.method(:system!)
        candidate.define_singleton_method(:system!) do |*argv|
          system.call(*argv)
          if argv[0, 4] == ['systemctl', '--user', 'enable', '--now'] && argv.include?('workspace-codex@example-workspace.service')
            events << :native_started
            entry = send(:registry).entries.first
            socket = send(:instance_runtime, entry).fetch(:codex)
            send(:ensure_private_instance_runtime!, entry)
            sockets << UNIXServer.new(socket) unless File.socket?(socket)
          end
          if argv[0] == 'systemctl' && (argv.include?('start') || argv.include?('--now') || argv.include?('try-restart')) && argv.any? { |arg| arg.start_with?('workspace-portal@') }
            fixture.fetch(:forbidden) << argv
          end
        end
        %i[drain_portal_services quiesce_sessions probe_registration_plans! restart_codex_consumers].each do |method|
          candidate.define_singleton_method(method) { |*args, **options| fixture.fetch(:forbidden) << method; raise "unexpected generic #{method}" }
        end
        candidate.send(:workspace_host, arguments)
      end
      invoke = DevWorkspaceHost::Host.instance_method(:activate_installed).bind(host)
      fixture[:activate] = lambda do
        command = File.join(selected, 'bin/workspace-host')
        if host.instance_variable_get(:@inventory_transition)
          invoke.call(command)
        else
          host.send(:with_transition_lock) { invoke.call(command) }
        end
      end
      host.define_singleton_method(:activate_candidate) do |candidate, **|
        raise 'unadmitted target' unless candidate == operation.fetch('activationPackage')
        unless matching_marker
          plans.each { |entry, _plan| File.unlink(send(:registration_marker_path, entry)) if File.exist?(send(:registration_marker_path, entry)) }
        end
        fixture.fetch(:activate).call
        custody = send(:lock_pending_codex_update!, fixture.fetch(:pending))
        events << :activation_returned
        fixture[:after_activation]&.call
        plans.each { |entry, plan| send(:write_registration_marker, entry, native, plan) } unless failure == :marker
        if failure == :profile
          File.unlink(@profile)
          File.symlink(File.dirname(selected), @profile)
        elsif failure == :pending
          changed = send(:pending_codex_update).merge('workspaces' => [])
          File.write(send(:pending_codex_file), JSON.generate(changed))
        end
        {'candidate' => selected, 'plans' => plans, 'codex' => native,
         'profileToken' => startup.fetch('authorizedProfileToken'), 'pending' => fixture.fetch(:pending),
         'pendingCustody' => custody, 'maintenanceTarget' => startup.fetch('targetEnabled'),
         'quiesced' => [], 'restartRequired' => true}
      end
      fixture[:pending] = host.send(:pending_codex_update)
      wait = DevWorkspaceHost::Host.instance_method(:wait_for_codex_sockets).bind(host)
      host.define_singleton_method(:wait_for_codex_sockets) { wait.call; events << :socket_ready }
      verify = host.method(:verify_registration_semantics!)
      host.define_singleton_method(:verify_registration_semantics!) { |*args| verify.call(*args); events << :registration_verified }
      complete = DevWorkspaceHost::Host.instance_method(:complete_candidate_activation).bind(host)
      host.define_singleton_method(:complete_candidate_activation) { |activation| complete.call(activation) }
      if failure == :destination
        host.define_singleton_method(:portal_service_state) { |_| {'ActiveState' => 'inactive', 'MainPID' => '0'} }
      end
      yield host, operation, events, fixture
    ensure
      sockets&.each(&:close)
      FileUtils.remove_entry(runtime) if runtime
    end
  end

  def with_maintenance_worker(cancel: false, retry_once: false, fault: nil, source_recovered: false, after_ready: nil)
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      identity = '12345678-1234-4234-8234-123456789012'
      directory = File.join(host.instance_variable_get(:@state), 'maintenance', identity)
      FileUtils.mkdir_p(directory, mode: 0o700)
      entry = host.send(:registry).entries.fetch(0)
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])
      contract_path = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      File.write(contract_path, JSON.generate(JSON.parse(File.read(contract_path)).merge('maintenanceHeldCompletionPolicy' => 1, 'maintenancePolicy' => 2, 'maintenanceStateSchema' => 2)))
      prepared = prepared.merge('switchOperationId' => identity, 'maintenanceTarget' => true,
                                'sourcePlansDigest' => prepared.fetch('plansDigest'), 'sourceMaintenanceTarget' => true)
      operation = {'operationId' => identity, 'phase' => 'prepared', 'cutoverIntent' => false,
                   'preparation' => prepared, 'sourcePackage' => host.candidate,
                   'profile' => host.instance_variable_get(:@profile), 'sourceProfileToken' => prepared.fetch('profileToken'), 'sourceRecovered' => source_recovered,
                   'services' => [{'workspace' => entry.fetch('root'), 'unit' => 'workspace-codex@example-workspace.service', 'pid' => Process.pid}],
                   'terminalIntents' => [], 'drainedPortals' => []}
      events = []
      excluded = false
      retried = false
      fault_raised = false
      transition_lock = host.method(:with_transition_lock)
      host.define_singleton_method(:with_transition_lock) do |mode = File::LOCK_EX, &block|
        raise 'nested package exclusion' if excluded
        events << :exclusion
        excluded = true
        begin
          transition_lock.call(mode, &block)
        ensure
          excluded = false
        end
      end
      host.define_singleton_method(:maintenance_control) do |request, **_options|
        case request.fetch('action')
        when 'terminal-restoration'
          raise 'terminal identity observed without exclusion' unless excluded
          {'operation' => JSON.parse(JSON.generate(operation))}
        when 'inspect'
          {'operation' => JSON.parse(JSON.generate(operation))}
        when 'worker-claim'
          {'status' => 'worker-owned'}
        when 'pause'
          raise 'ack wait holds package exclusion' if excluded
          events << :wait
          after_ready&.call(host, paths, operation)
          {'status' => cancel ? 'cancelled' : 'ready'}
        when 'writers-drained'
          raise 'writer intent outside exclusion' unless excluded
          operation['drainedPortals'] = request.fetch('operation').fetch('drainedPortals')
          {'status' => 'draining-writers'}
        when 'source-current'
          events << :source_current
          {'status' => 'source-current'}
        when 'stop-intent'
          raise 'native stop outside exclusion' unless excluded
          events << :native_stop
          operation['cutoverIntent'] = true
          {'status' => 'stopping-native'}
        when 'sources-stopped'
          operation['sourcesStopped'] = true
          {'status' => 'sources-stopped'}
        when 'activation-intent'
          raise 'target admitted before source exit' unless operation.fetch('sourcesStopped')
          events << :activation_intent
          operation['activationIntent'] = true
          {'status' => 'activation-admitted'}
        when 'continue'
          raise 'continuation lacks exclusion' unless excluded
          events << :continuation
          operation['phase'] = 'resuming'
          operation['continuationsSettled'] = true
          {'status' => 'continued'}
        when 'cancelled'
          raise 'cancel after native intent' if operation['cutoverIntent']
          operation['phase'] = 'resuming'
          operation['cancelRequested'] = true
          operation['noticeCleanupComplete'] = true
          {'status' => 'cancelling'}
        when 'cancel-notices'
          {'status' => 'cancelling'}
        when 'restoration-begin'
          intent = request.fetch('restoration').merge('portals' => operation.fetch('drainedPortals'),
                                                     'terminals' => operation.fetch('terminalIntents'), 'completed' => false)
          raise 'restoration intent changed' if operation['restoration'] && operation['restoration'] != intent
          operation['restoration'] = intent
          operation['phase'] = 'resuming'
          events << :restoration_intent
          {'status' => 'restoring'}
        when 'restoration-complete'
          raise 'finalize before owned effects' unless events.include?(:terminals_restored) && events.include?(:writers_restored)
          if fault == :before_finalize && !fault_raised
            fault_raised = true
            raise DevWorkspaceHost::Error, 'interrupted after restoration effects'
          end
          operation.fetch('restoration')['completed'] = true
          result = operation.fetch('restoration').fetch('outcome')
          operation['phase'] = result == 'updated' ? 'complete' : 'cancelled'
          operation['outcome'] = result == 'cancelled' ? '' : result
          events << :finalized
          {'status' => operation.fetch('phase')}
        when 'recovery-required'
          operation['phase'] = 'recovery-required' unless %w[complete cancelled].include?(operation.fetch('phase'))
          {'status' => 'recovery-required'}
        else
          raise "unexpected control action #{request['action']}"
        end
      end
      host.define_singleton_method(:require_no_unfinished_lifecycle_operations!) { |**_options| nil }
      host.define_singleton_method(:portal_service_state) { |_unit| {'ActiveState' => 'active', 'MainPID' => Process.pid.to_s} }
      host.define_singleton_method(:drain_portal_services) do |except: []|
        raise 'lost restoration set' unless operation.fetch('drainedPortals').include?('workspace-portal@example-workspace.service')
        events << :writers_joined
        operation.fetch('drainedPortals')
      end
      host.define_singleton_method(:quiesce_sessions) do |**options|
        raise 'terminal missing maintenance authority' unless excluded && options[:maintenance_operation] == identity
        events << :terminals_quiesced
        []
      end
      host.define_singleton_method(:maintenance_verify_source_exit!) { |_operation| events << :successful_exit }
      host.define_singleton_method(:activate_candidate) do |_candidate, **_options|
        raise 'profile selected without durable target intent' unless operation['activationIntent']
        events << :profile
        {'profileToken' => send(:profile_link_token)}
      end
      host.define_singleton_method(:complete_candidate_activation) { |_activation| events << :ready }
      host.define_singleton_method(:maintenance_restore_writers) do |owned|
        raise 'foreign portal restoration' unless owned.fetch('drainedPortals', []) == operation.fetch('drainedPortals')
        events << :writers_restored
        if fault == :portal && !fault_raised
          fault_raised = true
          raise DevWorkspaceHost::Error, 'portal restoration interrupted'
        end
      end
      host.define_singleton_method(:restore_quiesced_sessions) do |_sessions, **_options|
        events << :terminals_restored
        if fault == :terminal && !fault_raised
          fault_raised = true
          raise DevWorkspaceHost::Error, 'terminal restoration interrupted'
        end
      end
      yield host, operation, events
    end
  end
end

class WorkspaceHostTest < Minitest::Test
  def test_maintenance_holds_inactive_native_until_exact_target_grant
    with_transition_host do |host, paths|
      entry = host.send(:registry).entries.first
      directory = File.join(host.instance_variable_get(:@state), 'maintenance')
      FileUtils.mkdir_p(directory)
      File.write(File.join(directory, 'startup.json'), '{}')
      operation = {'schema' => 2, 'operationId' => 'own', 'phase' => 'pausing', 'services' => [], 'activationIntent' => false}
      startup = {'pending' => false}
      host.define_singleton_method(:maintenance_control) { |_, **| {'status' => 'pausing', 'operation' => operation} }
      host.define_singleton_method(:maintenance_startup_selection) { startup }
      assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_native_admission!, entry) }
      operation['activationIntent'] = true
      startup = {'pending' => true, 'operationId' => 'wrong'}
      assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_native_admission!, entry) }
      startup = {'pending' => true, 'operationId' => 'own'}
      host.send(:maintenance_native_admission!, entry)
      operation['phase'] = 'complete'
      startup = {'pending' => false}
      host.send(:maintenance_native_admission!, entry)
      # Old owner semantics remain service-scoped rather than adopting schema2.
      operation['schema'] = 1
      operation['phase'] = 'awaiting-ready'
      host.send(:maintenance_native_admission!, entry)
      refute(host.events.any? { |event| event.first == :profile_set })
    end
  end
end

class WorkspaceHostTest < Minitest::Test
  def test_cancellation_resume_serializes_native_stop_after_admitted_dispatch
    with_maintenance_worker(cancel: true) do |host, operation, _events|
      entered, release, stop_recorded, stop_blocked = Queue.new, Queue.new, Queue.new, Queue.new
      native = []
      original_control = host.method(:maintenance_control)
      host.define_singleton_method(:maintenance_control) do |request, **options|
        if request.fetch('action') == 'continue'
          # This is after admission/final StopRevision read, before native Send.
          entered << true
          release.pop
          native << :resume_dispatch
        end
        original_control.call(request, **options)
      end
      worker = Thread.new { host.send(:maintenance_cancel_restore, JSON.parse(JSON.generate(operation))) }
      Timeout.timeout(3) { entered.pop }
      stop = Thread.new do
        stop_recorded << true # Stop intent stays ahead of shared exclusion.
        path = host.send(:transition_lock_file)
        File.open(path, File::RDWR) do |file|
          acquired = file.flock(File::LOCK_SH | File::LOCK_NB)
          stop_blocked << !acquired
          file.flock(File::LOCK_SH) unless acquired
          native << :stop_interrupt
        end
      end
      Timeout.timeout(3) { stop_recorded.pop }
      assert(Timeout.timeout(3) { stop_blocked.pop }, 'Stop native interrupt escaped the cancellation exclusion')
      assert_empty(native)
      release << true
      worker.value
      stop.value
      assert_equal(%i[resume_dispatch stop_interrupt], native)
      assert_equal('cancelled', operation.fetch('phase'))
    ensure
      release << true if release && worker&.alive?
      worker&.join
      stop&.join
    end
  end

  def test_cancellation_resume_rechecks_source_and_token_before_dispatch
    %w[sourcePackage sourceProfileToken profile operationId].each do |field|
      with_maintenance_worker(cancel: true) do |host, operation, events|
        original = host.method(:maintenance_control)
        host.define_singleton_method(:maintenance_control) do |request, **options|
          result = original.call(request, **options)
          if request.fetch('action') == 'inspect'
            result.fetch('operation')[field] = field == 'sourcePackage' ? '/wrong-source' : 'wrong-identity'
          end
          result
        end
        assert_raises(DevWorkspaceHost::Error) { host.send(:maintenance_cancel_restore, operation) }
        refute_includes(events, :continuation)
        refute_includes(events, :terminals_restored)
      end
    end
  end
end

require_relative '../support/coordination_fixture'

class WorkspaceHostTest < Minitest::Test
  def test_maintenance_source_recovery_validates_retained_attempt_before_intent
    with_maintenance_worker(source_recovered: true) do |host, operation, events|
      fixture = Object.new.extend(CoordinationFixture)
      fixture.setup
      source = operation.fetch('sourcePackage')
      entry = host.send(:registry).entries.first
      fixture.instance_variable_set(:@state, host.instance_variable_get(:@state))
      fixture.instance_variable_set(:@workspace, entry.fetch('root'))
      fixture.instance_variable_set(:@package, source)
      fixture.instance_variable_set(:@profile, host.instance_variable_get(:@profile))
      fixture.instance_variable_set(:@entry, entry.merge('socket' => '/fixture/codex.sock', 'authority' => File.join(source, 'authority'), 'portalUrl' => 'https://fixture.test'))
      catalog = fixture.instance_variable_get(:@catalog)
      adapter = File.realpath(RbConfig.ruby)
      catalog['adapters'] = {'fixture' => {'protocol' => 1, 'command' => adapter}}
      catalog['machines'] = {'machine' => {'id' => 'fixture:machine', 'aliases' => ['alias'], 'adapter' => 'fixture', 'configurationRepository' => 'code', 'selector' => 'fixture'}}
      catalog['profileMachine'] = 'fixture:machine'
      fixture.install_catalog
      engine = fixture.engine
      fixture.instance_variable_set(:@engine, engine)
      fixture.git('clone', '--bare', fixture.instance_variable_get(:@remote), File.join(entry.fetch('root'), 'repos/code.git'))
      person = fixture.owner('maintenance-claim')
      target = make_package(File.dirname(source), 'original-target')
      prepared = operation.fetch('preparation').merge('candidatePackage' => target, 'coverage' => [])
      artifact = engine.save_artifact(prepared)
      snapshot = engine.prepare_snapshot(person, 'profile_activate', {'preparedArtifact' => artifact.fetch('id'), 'candidatePackage' => target,
        'expectedProfileToken' => artifact.fetch('profileToken'), 'coverage' => []}, fixture.evidence(person))
      approval = fixture.approval(person, snapshot, kind: 'deploy', scope: [{'machine' => 'fixture:machine', 'actions' => ['profile_activate'], 'reboot' => false}])
      reservation = engine.mutate(person, 'reserve', fixture.request('target' => 'alias', 'mode' => 'deploy_first', 'approvalId' => approval, 'integrationObligations' => []))
      engine.mutate(person, 'submit', fixture.request('kind' => 'profile_activate', 'dependsOn' => [], 'approvalId' => approval, 'reservationId' => reservation.fetch('id'), 'snapshot' => snapshot))
      job = engine.claim(owner_id: person.fetch('id')).first
      operation['preparation'] = artifact.merge('coordinationAttempt' => job.fetch('attempt'))
      operation['candidatePackage'] = target
      operation['cutoverIntent'] = true
      operation['activationIntent'] = false
      operation['sourcesStopped'] = false # validation must not depend on this later receipt
      host.define_singleton_method(:coordination_store) { engine.store }
      host.define_singleton_method(:coordination_catalog) { engine.catalog }
      host.define_singleton_method(:coordination_engine) { |_| engine }
      host.instance_variable_set(:@coordination_attempt, job.fetch('attempt'))
      host.instance_variable_set(:@maintenance_operation, operation.fetch('operationId'))
      refute(host.instance_variable_get(:@env).key?('DEV_WORKSPACE_CLAIM_ID'))
      contract = File.join(source, 'share/dev-workspace/coordination-contract.json')
      File.write(contract, JSON.generate(WorkspaceCoordination::CONTRACT))
      source_view = artifact.merge('candidatePackage' => source, 'candidateCodex' => artifact.fetch('sourceCodex'),
        'maintenanceTarget' => artifact.fetch('sourceMaintenanceTarget'), 'plansDigest' => artifact.fetch('sourcePlansDigest'), 'coordinationAttempt' => job.fetch('attempt'))
      # The real package compatibility reader requires canonical production
      # metadata; no remote command is executed by this profile-only fixture.
      catalog['repositories']['code']['remote'] = 'git@github.com:example/maintenance-fixture.git'
      fixture.install_catalog
      original = JSON.parse(JSON.generate(operation))
      original_ledger = engine.store.read
      host.send(:with_transition_lock) { host.send(:validate_candidate_preparation!, source, prepared: source_view) }
      mutations = [
        ->(o) { o['sourceRecovered'] = false }, ->(o) { o['cutoverIntent'] = false },
        ->(o) { o['sourcePackage'] = '/wrong-source' }, ->(o) { o['sourceProfileToken'] = 'wrong-token' },
        ->(o) { o['operationId'] = SecureRandom.uuid }, ->(o) { o['profile'] = '/wrong-profile' },
        ->(o) { o['preparation']['coordinationAttempt'] = SecureRandom.uuid },
        ->(o) { o['preparation']['id'] = 'sha256:' + 'f' * 64 },
        ->(o) { o['preparation']['pauseTimeout'] = 123 },
        ->(o) { o['activationNative'] = '/conflicting-intent' }
      ]
      mutations.each do |mutate|
        operation.replace(JSON.parse(JSON.generate(original))); mutate.call(operation)
        error = assert_raises(WorkspaceCoordination::Error) do
          host.send(:with_transition_lock) { host.send(:validate_candidate_preparation!, source, prepared: source_view) }
        end
        assert_match(/exact admitted machine claim|prepared artifact/, error.message)
        refute_includes(events, :activation_intent)
      end
      operation.replace(JSON.parse(JSON.generate(original)))
      artifact_path = File.join(engine.store.root, 'sources', artifact.fetch('id').delete_prefix('sha256:'), 'artifact.json')
      artifact_bytes = File.binread(artifact_path)
      File.write(artifact_path, JSON.generate(artifact.merge('pauseTimeout' => 999)))
      assert_raises(WorkspaceCoordination::Error) do
        host.send(:with_transition_lock) { host.send(:validate_candidate_preparation!, source, prepared: source_view) }
      end
      File.binwrite(artifact_path, artifact_bytes)
      control = host.method(:maintenance_control)
      host.define_singleton_method(:maintenance_control) do |request, **options|
        if request.fetch('action') == 'source-current'
          events << :validated_before_stop
        elsif request.fetch('action') == 'activation-intent'
          raise 'source target changed' unless request.fetch('operation').fetch('activationPackage') == source
          raise 'intent before validation/stop' unless events.include?(:validated_before_stop) && events.include?(:successful_exit)
        end
        control.call(request, **options)
      end
      host.send(:maintenance_worker_command, [operation.fetch('operationId')])
      assert_equal('cancelled', operation.fetch('phase'))
      assert_equal('source-recovered', operation.fetch('outcome'))
      assert_operator(events.index(:validated_before_stop), :<, events.index(:activation_intent))
      assert_equal(original_ledger, engine.store.read, 'recovery rewrote the attempt or reservation')
      assert_equal(artifact, engine.artifact!(artifact.fetch('id')))
      assert_equal(target, operation.fetch('preparation').fetch('candidatePackage'))
      operation.replace(JSON.parse(JSON.generate(original)))
      host.instance_variable_set(:@maintenance_operation, operation.fetch('operationId'))
      host.instance_variable_set(:@coordination_attempt, job.fetch('attempt'))
      File.unlink(host.instance_variable_get(:@profile))
      File.symlink(target, host.instance_variable_get(:@profile))
      assert_raises(WorkspaceCoordination::Error) do
        host.send(:with_transition_lock) { host.send(:validate_candidate_preparation!, source, prepared: source_view) }
      end
      assert_equal(original_ledger, engine.store.read)

    ensure
      fixture&.teardown
    end
  end
end
