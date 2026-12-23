# frozen_string_literal: true

require_relative '../support/workspace_host_test_case'
require 'timeout'
require_relative '../support/pi_creation_fixture'

class WorkspaceHostTest < Minitest::Test
  include PiCreationFixture

  def test_no_codex_restart_switch_preserves_the_original_launch
    with_no_codex_restart_switch do |host, paths, marker, original|
      assert_equal(0, host.run('workspace-host', no_codex_restart_args(paths)), host.instance_variable_get(:@err).string)
      assert_equal(host.candidate, File.realpath(host.instance_variable_get(:@profile)))
      assert_equal(original, File.binread(marker))
      assert_nil(host.send(:pending_codex_update))
      assert(host.events.any? { |event| event.include?('workspace-tmux@example-workspace.service') && event.include?('--now') })
      assert_no_codex_activation_effects(host)
    end
  end

  def test_no_codex_restart_refuses_drift_at_each_activation_decision
    %i[parent selected configuration reconciliation].each do |phase|
      with_no_codex_restart_switch do |host, paths, marker, original|
        profile = host.instance_variable_get(:@profile)
        predecessor = File.realpath(profile)
        case phase
        when :parent
          validate = host.method(:validate_candidate_preparation!)
          host.define_singleton_method(:validate_candidate_preparation!) do |*args, **options|
            result = validate.call(*args, **options)
            File.unlink(marker)
            result
          end
        when :selected
          activate = host.method(:activate_installed)
          host.define_singleton_method(:activate_installed) do |command|
            File.unlink(marker)
            activate.call(command)
          end
        when :configuration
          install = host.method(:install_links)
          host.define_singleton_method(:install_links) do |**options|
            install.call(**options)
            File.unlink(marker) if @selected_switch_pending
          end
        when :reconciliation
          configure = host.method(:configure_user_services)
          host.define_singleton_method(:configure_user_services) do |**options|
            configure.call(**options)
            File.unlink(marker)
          end
        end

        assert_equal(1, host.run('workspace-host', no_codex_restart_args(paths)), phase)
        assert_includes(host.instance_variable_get(:@err).string, 'This switch would restart Codex.')
        assert_no_codex_activation_effects(host)
        if phase == :parent
          assert_equal(predecessor, File.realpath(profile))
          assert_nil(host.send(:pending_codex_update))
        else
          assert_equal(host.candidate, File.realpath(profile))
          assert_equal(true, host.send(:pending_codex_update).fetch('no_codex_restart'))
        end
        refute(host.events.any? { |event| event.include?('daemon-reload') }) unless phase == :reconciliation
        File.write(marker, original)
      end
    end
  end

  def test_no_codex_restart_recovers_the_original_pending_on_either_side_of_selection
    [false, true].each do |selected|
      with_no_codex_restart_switch do |host, paths, marker, original|
        profile = host.instance_variable_get(:@profile)
        predecessor = File.realpath(profile)
        initial = host.method(:system!)
        interrupt = true
        host.define_singleton_method(:system!) do |*args|
          if interrupt && args[0, 4] == ['nix-env', '--profile', profile, '--set']
            interrupt = false
            initial.call(*args) if selected
            throw :profile_interrupted, :lost_parent
          end
          initial.call(*args)
        end
        assert_equal(:lost_parent, catch(:profile_interrupted) { host.run('workspace-host', no_codex_restart_args(paths)) })
        assert_equal(selected ? host.candidate : predecessor, File.realpath(profile))
        pending = host.send(:pending_codex_file)
        identity = host.send(:pending_codex_file_identity, File.stat(pending))
        bytes = File.binread(pending)
        assert_equal(true, JSON.parse(bytes).fetch('no_codex_restart'))

        host.events.clear
        host.executing_package = File.realpath(profile)
        [
          ['reconcile-codex', '--pending-only'], ['reconcile-codex'], ['resume'],
          ['switch', '--source', paths.fetch(:source)]
        ].each do |args|
          assert_equal(1, host.run('workspace-host', args))
          assert_equal(bytes, File.binread(pending))
          assert_equal(identity, host.send(:pending_codex_file_identity, File.stat(pending)))
          refute(host.events.any? { |event| event.include?('daemon-reload') || event.first == :profile_set })
          assert_no_codex_activation_effects(host)
        end

        host.executing_package = host.candidate
        if !selected
          host.fail_set_before_profile = true
          assert_equal(1, host.run('workspace-host', no_codex_restart_args(paths)))
          assert_equal(bytes, File.binread(pending))
          assert_equal(identity, host.send(:pending_codex_file_identity, File.stat(pending)))
        end
        invoke = host.method(:activate_installed)
        host.define_singleton_method(:activate_installed) do |command|
          raise 'guarded pending was rewritten' unless File.binread(pending) == bytes &&
            pending_codex_file_identity(File.stat(pending)) == identity
          invoke.call(command)
        end
        host.events.clear
        assert_equal(0, host.run('workspace-host', no_codex_restart_args(paths, from_candidate: !selected)),
                     host.instance_variable_get(:@err).string)
        assert_equal(host.candidate, File.realpath(profile))
        assert_nil(host.send(:pending_codex_update))
        assert_equal(selected ? 0 : 1, host.events.count { |event| event.first == :profile_set })
        assert_equal(original, File.binread(marker))
        assert_no_codex_activation_effects(host)
      end
    end
  end

  def test_no_codex_restart_refuses_an_unowned_entry
    %i[claim source predecessor_fd inventory].each do |fault|
      with_no_codex_restart_switch do |host, paths, _marker, _original|
        profile = host.instance_variable_get(:@profile)
        predecessor = File.realpath(profile)
        case fault
        when :claim
          host.instance_variable_get(:@env).delete('DEV_WORKSPACE_CLAIM_ID')
        when :source
          host.executing_package = predecessor
        when :predecessor_fd
          path = File.join(predecessor, 'share/workspace-portal/runtime-contract.json')
          contract = JSON.parse(File.read(path))
          contract['activationTransitionFD'] = 2
          File.write(path, JSON.generate(contract))
        when :inventory
          host.define_singleton_method(:scan_retained_snajpagent) { |*, **| 'unknown' }
        end
        assert_equal(1, host.run('workspace-host', no_codex_restart_args(paths)), fault)
        assert_equal(predecessor, File.realpath(profile))
        assert_nil(host.send(:pending_codex_update))
        assert_no_codex_activation_effects(host)
      end
    end
  end

  def test_no_codex_restart_refuses_a_different_pending_target
    with_no_codex_restart_switch do |host, paths, _marker, _original|
      plans = host.send(:registration_plans, package: host.candidate)
      host.send(:write_pending_codex_update, host.candidate, paths.fetch(:old_codex), plans, no_codex_restart: true)
      path = host.send(:pending_codex_file)
      original = File.binread(path)
      identity = host.send(:pending_codex_file_identity, File.stat(path))
      profile = host.instance_variable_get(:@profile)
      predecessor = File.realpath(profile)

      assert_equal(1, host.run('workspace-host', no_codex_restart_args(paths)))
      assert_includes(host.instance_variable_get(:@err).string, host.send(:pending_codex_target_changed))
      assert_equal(predecessor, File.realpath(profile))
      assert_equal(original, File.binread(path))
      assert_equal(identity, host.send(:pending_codex_file_identity, File.stat(path)))
      assert_no_codex_activation_effects(host)
    end
  end

  def test_no_codex_restart_selected_activator_requires_the_inherited_lock
    with_no_codex_restart_switch do |host, paths, _marker, _original|
      inherited = host.method(:inherited_exclusive_transition_file)
      host.define_singleton_method(:inherited_exclusive_transition_file) do |held_only: false|
        held_only ? false : inherited.call
      end
      assert_equal(1, host.run('workspace-host', no_codex_restart_args(paths)))
      assert_equal(true, host.send(:pending_codex_update).fetch('no_codex_restart'))
      refute(host.events.any? { |event| event.include?('--now') })
      assert_no_codex_activation_effects(host)
    end
  end

  def test_no_codex_restart_refuses_inactive_services_before_selection
    %w[codex tmux].each do |kind|
      with_no_codex_restart_switch do |host, paths, _marker, _original|
        predecessor = host.send(:profile_link_token)
        timer = File.join(host.instance_variable_get(:@home), '.config/systemd/user/workspace-auto-archive@.timer')
        FileUtils.mkdir_p(File.dirname(timer))
        File.write(timer, '')
        active = host.method(:portal_service_state)
        host.define_singleton_method(:portal_service_state) do |unit|
          next active.call(unit) unless unit == "workspace-#{kind}@example-workspace.service"

          {'ActiveState' => 'inactive', 'MainPID' => '0', 'ControlPID' => '0'}
        end

        assert_equal(1, host.run('workspace-host', no_codex_restart_args(paths)), kind)
        assert_includes(host.instance_variable_get(:@err).string,
                        'Codex and tmux must already be running to switch with --no-codex-restart.')
        assert_equal(predecessor, host.send(:profile_link_token), kind)
        assert_nil(host.send(:pending_codex_update))
        assert_empty(host.events.reject { |event| event.first == :registration_probed }, kind)
      end
    end
  end

  def test_no_codex_restart_refuses_services_that_become_inactive_after_selection
    %w[codex tmux].each do |kind|
      with_no_codex_restart_switch do |host, paths, _marker, _original|
        profile = host.instance_variable_get(:@profile)
        active = host.method(:portal_service_state)
        host.define_singleton_method(:portal_service_state) do |unit|
          next active.call(unit) unless unit == "workspace-#{kind}@example-workspace.service" &&
            File.realpath(profile) == candidate

          {'ActiveState' => 'inactive', 'MainPID' => '0', 'ControlPID' => '0'}
        end

        assert_equal(1, host.run('workspace-host', no_codex_restart_args(paths)), kind)
        assert_includes(host.instance_variable_get(:@err).string,
                        'Codex and tmux must already be running to switch with --no-codex-restart.')
        assert_equal(host.candidate, File.realpath(profile))
        assert_equal(true, host.send(:pending_codex_update).fetch('no_codex_restart'))
        refute(host.events.any? { |event| event.include?('--now') })
        assert_no_codex_activation_effects(host)
      end
    end
  end

  def test_no_codex_restart_pending_rejects_noncanonical_flags
    with_no_codex_restart_switch do |host, _paths, _marker, _original|
      package = File.realpath(host.instance_variable_get(:@profile))
      plans = host.send(:registration_plans, package:)
      host.send(:write_pending_codex_update, package, File.realpath(host.send(:active_codex)), plans)
      path = host.send(:pending_codex_file)
      ordinary = File.read(path)
      refute_includes(ordinary, 'no_codex_restart')
      ['"no_codex_restart":false', '"no_codex_restart":null', '"no_codex_restart":"true"',
       '"no_codex_restart":true,"no_codex_restart":true', '"no_codex_restart":true,"other":true'].each do |field|
        File.write(path, ordinary.sub('{', "{#{field},"))
        assert_raises(DevWorkspaceHost::Error) { host.send(:pending_codex_update) }
      end
    end
  end

  def with_no_codex_restart_switch
    with_transition_host do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      host.candidate = make_package(paths.fetch(:root), 'no-codex-restart-candidate')
      host.executing_package = host.candidate
      host.busy = ['live Codex pane']
      host.instance_variable_get(:@env)['DEV_WORKSPACE_CLAIM_ID'] = 'fixture-claim'
      host.define_singleton_method(:require_coordination_profile_claim!) do |candidate|
        raise DevWorkspaceHost::Error, 'fixture claim mismatch' unless @env['DEV_WORKSPACE_CLAIM_ID'] == 'fixture-claim' && candidate == self.candidate
      end
      host.define_singleton_method(:portal_service_state) do |_unit|
        {'ActiveState' => 'active', 'MainPID' => '37', 'ControlPID' => '0'}
      end
      host.define_singleton_method(:drain_portal_services) do |**_options|
        @events << [:portals_drained]
        []
      end
      configure = DevWorkspaceHost::Host.instance_method(:configure_user_services)
      host.define_singleton_method(:configure_user_services) { |**options| configure.bind_call(self, **options) }
      use_real_snajpagent_selected_activation(host)
      entry = host.send(:registry).entries.first
      marker = host.send(:registration_marker_path, entry)
      host.events.clear
      yield host, paths, marker, File.binread(marker)
    end
  end

  def no_codex_restart_args(paths, from_candidate: true)
    ['switch', '--source', paths.fetch(:source), '--no-codex-restart'] + (from_candidate ? ['--from-candidate'] : [])
  end

  def assert_no_codex_activation_effects(host)
    refute(host.events.any? do |event|
      %i[portals_drained sessions_quiesced quiesce_invocation consumers_restarted sessions_restored].include?(event.first) ||
        event.any? { |part| part.to_s.start_with?('workspace-maintenance@') }
    end, host.events.inspect)
  end

  def with_stopped_pi_profile_transition
    with_transition_host do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      host.candidate = make_package(paths.fetch(:root), 'pi-transition-candidate')
      contract_path = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      File.write(contract_path, JSON.generate(JSON.parse(File.read(contract_path)).merge(WorkspaceSessionBackends::FIELDS)))
      workspace = host.send(:registry).entries.first.fetch('root')
      records = pi_creation_records(workspace, ready: false)
      records[:receipt]['state'] = 'failed'
      saved = write_pi_creation_records(host.instance_variable_get(:@state), workspace, records)
      File.unlink(saved.delete(:completion))
      host.events.clear
      yield host, paths, records, saved
    end
  end

  def test_stopped_pi_transition_refuses_incomplete_or_native_bundles
    %w[running missing-journal missing-companion missing-binding mismatch native-intent native-null successor unrelated].each do |fault|
      with_stopped_pi_profile_transition do |host, paths, records, saved|
        case fault
        when 'running' then records[:receipt]['state'] = 'running'
        when 'missing-journal' then File.unlink(saved.fetch(:journal))
        when 'missing-companion' then File.unlink(saved.fetch(:intent))
        when 'missing-binding' then File.unlink(saved.fetch(:binding))
        when 'mismatch' then records[:receipt]['receiptId'] = '1' * 64
        when 'native-intent' then records[:journal].merge!('native_create_started' => true, 'native_generation' => 'e' * 64)
        when 'native-null' then records[:journal]['native'] = nil
        when 'successor' then records[:binding]['revision'] = 2
        when 'unrelated' then File.write(File.join(File.dirname(saved.fetch(:journal)), 'other.start.json'), '{}')
        end
        {receipt: :receipt, journal: :journal, binding: :binding}.each do |key, value|
          File.write(saved.fetch(key), JSON.generate(records.fetch(value))) if File.exist?(saved.fetch(key))
        end
        profile = host.send(:profile_link_token)
        assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]), fault)
        assert_equal(profile, host.send(:profile_link_token), fault)
        refute(host.events.any? { |event| %i[profile_set configured sessions_quiesced consumers_restarted].include?(event.first) }, fault)
      end
    end
  end

  def test_stopped_pi_transition_registration_drift_refuses_before_maintenance
    with_stopped_pi_profile_transition do |host, paths, _, _|
      original = host.method(:prepare_profile)
      host.define_singleton_method(:prepare_profile) do |*arguments, **options|
        result = original.call(*arguments, **options)
        self.registration_argv = ['-c', 'agents.dw_changed.config_file=/nix/store/changed-role.toml']
        result
      end
      host.define_singleton_method(:start_maintenance_switch) { |_| raise 'maintenance must not be reached' }
      profile = host.send(:profile_link_token)
      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_includes(host.instance_variable_get(:@err).string, 'unchanged native registration')
      assert_equal(profile, host.send(:profile_link_token))
      refute(host.events.any? { |event| %i[profile_set configured sessions_quiesced consumers_restarted].include?(event.first) })
    end
  end

  def test_stopped_pi_transition_exclusive_recheck_and_other_operations_stay_strict
    with_stopped_pi_profile_transition do |host, paths, records, saved|
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_no_unfinished_lifecycle_operations!) }
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])
      records[:receipt]['state'] = 'running'
      File.write(saved.fetch(:receipt), JSON.generate(records[:receipt]))
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:with_transition_lock) { host.send(:validate_candidate_preparation!, host.candidate, prepared:) }
      end
      refute(host.events.any? { |event| %i[profile_set configured sessions_quiesced consumers_restarted].include?(event.first) })
    end
  end

  def test_stopped_pi_transition_selected_activation_requires_exact_pending_target
    with_stopped_pi_profile_transition do |host, paths, _, _|
      host.executing_package = host.candidate
      host.instance_variable_get(:@env)['DEV_WORKSPACE_ACTIVATION'] = '1'
      assert_equal(1, host.run('workspace-host', ['_activate']))
      assert_includes(host.instance_variable_get(:@err).string, 'superseded package generation')
      profile = host.instance_variable_get(:@profile)
      File.unlink(profile); File.symlink(host.candidate, profile)
      plans = host.send(:registration_plans, package: host.candidate)
      codex = File.realpath(host.send(:codex_for_package, host.candidate))
      host.send(:write_pending_codex_update, host.candidate, codex, plans)
      pending = JSON.parse(JSON.generate(host.send(:pending_codex_update)))
      pending['workspaces'][0]['registration_digest'] = 'b' * 64
      File.write(host.send(:pending_codex_file), JSON.generate(pending))
      with_inherited_activation_transition(host) do
        assert_equal(1, host.run('workspace-host', ['_activate']))
      end
      assert_includes(host.instance_variable_get(:@err).string, 'preserved Pi creation requires the exact selected pending transition')
      refute(host.events.any? { |event| %i[configured sessions_quiesced consumers_restarted].include?(event.first) })
    end
  end

  def test_daybreak_creation_journal_requires_compatible_target_after_completion
    with_transition_host do |host, _paths|
      workspace = host.send(:registry).entries.first.fetch('root')
      slug = '2026-12-11-daybreak'
      directory = File.join(workspace, 'worktrees', '.locks')
      FileUtils.mkdir_p(directory, mode: 0o700)
      File.write(File.join(directory, "#{slug}.creation.json"), JSON.generate(
        'schema' => 1, 'state' => 'ready', 'slug' => slug, 'run_codex' => true,
        'goal_sha256' => 'a' * 64, 'daybreak' => true
      ), perm: 0o600)
      target = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(target)).reject { |key| key == 'codexDaybreakCreationPolicy' }
      File.write(target, JSON.generate(contract))
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate) }
      assert_includes(error.message, 'Daybreak')
      File.write(target, JSON.generate(contract.merge('codexDaybreakCreationPolicy' => 1)))
      host.send(:require_compatible_session_backends!, host.candidate)
    end
  end

  def test_pi_preparation_target_fence_precedes_transition_effects
    with_transition_host do |host, _|
      workspace = host.send(:registry).entries.first.fetch('root')
      host.team_preflight_output = JSON.generate('schema' => 2, 'required' => false, 'sessions' => [],
        'piPreparations' => [{'workspace' => workspace, 'requestId' => '11111111-1111-4111-8111-111111111111'}])
      target = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(target)).merge(WorkspaceSessionBackends::FIELDS).merge(WorkspaceSessionBackends::WORKFLOW_FIELDS).merge('piRoleInstructions' => 1)
      File.write(target, JSON.generate(contract))
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate) }
      assert_includes(error.message, 'retained Pi preparation')
      contract['piPreparationSchema'] = 2
      File.write(target, JSON.generate(contract))
      host.send(:require_compatible_session_backends!, host.candidate)
      refute_includes(host.events, [:sessions_quiesced])
      refute_includes(host.events, [:configured])
    end
  end

  def test_pi_preparation_rechecks_the_prepared_target_after_readiness_wait
    with_transition_host do |host, paths|
      workspace = host.send(:registry).entries.first.fetch('root')
      target = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(target)).merge(WorkspaceSessionBackends::FIELDS).merge(WorkspaceSessionBackends::WORKFLOW_FIELDS).merge('piRoleInstructions' => 1)
      contract.delete('piPreparationSchema')
      File.write(target, JSON.generate(contract))
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])
      host.team_preflight_output = JSON.generate('schema' => 2, 'required' => false, 'sessions' => [],
        'piPreparations' => [{'workspace' => workspace, 'requestId' => '11111111-1111-4111-8111-111111111111'}])
      error = assert_raises(DevWorkspaceHost::Error) do
        host.send(:with_transition_lock) { host.send(:validate_candidate_preparation!, host.candidate, prepared:) }
      end
      assert_includes(error.message, 'retained Pi preparation')
      refute(host.events.any? { |event| event.first == :profile_set })
      refute_includes(host.events, [:sessions_quiesced])
    end
  end

  def test_pi_preparation_zero_root_path_still_invokes_executing_reader
    with_transition_host do |host, paths|
      state = host.instance_variable_get(:@state)
      package = make_package(paths.fetch(:root), 'preparation-reader', empty_pi_state_root: state)
      helper = File.join(package, 'bin/workspace-portal')
      captured = File.join(package, 'pi-preflight-invocation.json')
      host.executing_package = package
      host.define_singleton_method(:run_pi_team_preflight) do |roots|
        DevWorkspaceHost::Host.instance_method(:run_pi_team_preflight).bind_call(self, roots)
      end
      host.send(:require_compatible_session_backends!, host.candidate, [])
      assert_equal({
        'argv' => ['pi-team-preflight', '--state-root', state],
        'absent' => %w[codex-teams monitor-operations session-communication progress-observers pi-runtime pi-questions pi-plans portal].map { |name| File.join(state, name) }
      }, JSON.parse(File.read(captured)))
      File.unlink(captured)
      %w[portal pi-runtime].each do |namespace|
        path = File.join(state, namespace)
        FileUtils.mkdir_p(path)
        assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate, []) }
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_pi_team_preflight, []) }
        refute(File.exist?(captured))
        Dir.rmdir(path)
        File.symlink(File.join(paths.fetch(:root), 'absent'), path)
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_pi_team_preflight, []) }
        refute(File.exist?(captured))
        File.unlink(path)
      end
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_pi_team_preflight, [paths.fetch(:root)]) }
      refute(File.exist?(captured))
      File.write(helper, "#!/bin/sh\nexit 1\n")
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate, []) }
      File.unlink(helper)
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate, []) }
    end
  end

  def test_pi_team_retired_binding_fence_requires_exact_target_before_effects
    with_transition_host do |host, _|
      workspace = host.send(:registry).entries.first.fetch('root')
      state = host.instance_variable_get(:@state)
      records = pi_creation_records(workspace)
      paths = write_pi_creation_records(state, workspace, records, receipt: false)
      File.unlink(paths.fetch(:binding))
      claim = {'source' => {'kind' => 'roster', 'id' => 'example'},
        'session' => {'workspace' => workspace, 'slug' => 'example', 'incarnation' => 'a' * 64},
        'lead' => {'incarnation' => 'b' * 64, 'nativeId' => 'native-lead'},
        'members' => [{'address' => 'implementer0', 'incarnation' => 'c' * 64, 'creationId' => 'd' * 64, 'initialInputId' => '2' * 32}]}
      host.team_preflight_output = JSON.generate('schema' => 1, 'required' => true, 'sessions' => [claim])
      target = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(target)).merge(session_backend_target_contract)
      File.write(target, JSON.generate(contract))
      before = paths.reject { |key, _| key == :binding }.to_h { |key, path| [key, File.binread(path)] }
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate) }
      assert_includes(error.message, 'retained Pi team records')
      contract['piTeamRecords'] = WorkspaceSessionBackends::TEAM_FIELDS
      File.write(target, JSON.generate(contract))
      host.send(:require_compatible_session_backends!, host.candidate)
      before.each { |key, bytes| assert_equal(bytes, File.binread(paths.fetch(key))) }
      File.unlink(paths.fetch(:journal))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate) }
      refute(File.exist?(host.instance_variable_get(:@profile)))
      refute_includes(host.events, [:sessions_quiesced])
      refute_includes(host.events, [:configured])
    end
  end

  def test_pi_team_transport_uses_executing_package_and_fails_closed
    with_transition_host do |host, paths|
      package = make_package(paths.fetch(:root), 'proven-reader')
      helper = File.join(package, 'bin/workspace-portal')
      captured = File.join(paths.fetch(:root), 'reader-argv')
      host.executing_package = package
      roots = host.send(:registry).entries.map { |entry| entry.fetch('root') }
      invoke = -> { DevWorkspaceHost::Host.instance_method(:run_pi_team_preflight).bind_call(host, roots) }
      File.write(helper, "#!/bin/sh\nprintf '%s\\n' \"$@\" > #{captured.shellescape}\nprintf '%s\\n' '{\"schema\":1,\"required\":false,\"sessions\":[]}'\n", mode: 'w', perm: 0700)
      output = invoke.call
      assert_equal(%w[pi-team-preflight --state-root] + [host.instance_variable_get(:@state), '--workspace'] + roots, File.readlines(captured, chomp: true))
      assert_equal(false, WorkspaceSessionBackends.team_preflight!(output, root: host.instance_variable_get(:@state), workspaces: roots)['required'])
      target = make_package(paths.fetch(:root), 'target-reader')
      selected = make_package(paths.fetch(:root), 'selected-reader')
      profile = host.instance_variable_get(:@profile)
      FileUtils.mkdir_p(File.dirname(profile))
      File.symlink(selected, profile)
      DevWorkspaceHost::Host.instance_method(:run_pi_team_preflight).bind_call(host, roots, target)
      assert_equal(%w[pi-team-preflight --state-root] + [host.instance_variable_get(:@state), '--workspace'] + roots +
        ['--source-package', selected, '--target-package', target], File.readlines(captured, chomp: true))
      File.write(helper, "#!/bin/sh\nexit 1\n")
      assert_raises(DevWorkspaceHost::Error) { invoke.call }
      File.write(helper, "#!/bin/sh\nprintf 'bad output'\n")
      assert_raises(WorkspaceSessionBackends::Error) { WorkspaceSessionBackends.team_preflight!(invoke.call, root: host.instance_variable_get(:@state), workspaces: roots) }
      File.write(helper, "#!/bin/sh\nhead -c 4194305 /dev/zero\n")
      assert_raises(DevWorkspaceHost::Error) { invoke.call }
      File.write(helper, "#!/bin/sh\nsleep 30\n")
      host.define_singleton_method(:pi_team_preflight_deadline) { Process.clock_gettime(Process::CLOCK_MONOTONIC) - 1 }
      error = assert_raises(DevWorkspaceHost::Error) { invoke.call }
      assert_includes(error.message, 'timed out')
      host.singleton_class.remove_method(:pi_team_preflight_deadline)
      File.unlink(helper)
      assert_raises(DevWorkspaceHost::Error) { invoke.call }
      refute_includes(host.events, [:sessions_quiesced])
      refute_includes(host.events, [:configured])
    end
  end

  def test_session_backend_metadata_requires_exact_integer_capabilities
    with_transition_host do |host, paths|
      candidate = host.candidate
      path = File.join(candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(path)).merge(session_backend_target_contract)
      session_backend_target_contract.each_key do |field|
        [nil, false, '1', 1.0, 0, 5, 6].each do |unsupported|
          next if field == 'piCreationSchema' && unsupported == 5
          File.write(path, JSON.generate(contract.merge(field => unsupported)))
          assert_raises(WorkspaceSessionBackends::Error) { WorkspaceSessionBackends.require_contract!(candidate) }
        end
      end
      File.write(path, JSON.generate(contract))
      WorkspaceSessionBackends.require_contract!(candidate)
      assert_equal(5, DevWorkspaceHost::RUNTIME_CONTRACT.fetch('piCreationSchema'))
    end
  end

  def test_session_backend_durable_without_runtime_refuses_before_transition_effects
    assert_session_backend_refuses_before_transition_effects('pi', 'no retained creation fence')
  end

  def test_session_backend_snajpagent_refuses_before_transition_effects
    with_transition_host do |host, paths|
      fixture = make_package(paths.fetch(:root), 'inventory-reader')
      host.executing_package = fixture
      write_snajpagent_inventory_fixture(fixture, '{"version":1,"disposition":"unknown","phases":[],"reason":"unverified"}')
      workspace = host.send(:registry).entries.first.fetch('root')
      binding = session_backend_binding_fixture(workspace)
      binding['backend'] = 'snajpagent'
      directory = WorkspaceSessionBackends.binding_directory(host.instance_variable_get(:@state), workspace)
      FileUtils.mkdir_p(directory, mode: 0700)
      path = File.join(directory, 'example.json')
      bytes = JSON.generate(binding)
      File.write(path, bytes, perm: 0600)

      error = assert_raises(DevWorkspaceHost::Error) { host.send(:prepare_profile, ['--source', paths.fetch(:source)]) }
      assert_equal('Cannot switch workspace packages because the retained snajpagent state could not be verified.', error.message)
      assert_equal(bytes, File.binread(path))
      refute(File.exist?(host.instance_variable_get(:@profile)))
      refute_includes(host.events, [:sessions_quiesced])
      refute_includes(host.events, [:configured])
    end
  end

  def test_snajpagent_inventory_rechecks_exclusive_before_profile_effects
    with_transition_host do |host, paths|
      fixture = make_package(paths.fetch(:root), 'inventory-reader')
      host.executing_package = fixture
      events = File.join(paths.fetch(:root), 'inventory-calls')
      reply = '{"version":1,"disposition":"absent","phases":[]}'
      write_snajpagent_inventory_fixture(fixture, reply, events:)
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])
      assert_equal(["shared
"], File.readlines(events))

      reply = '{"version":1,"disposition":"retained","phases":["preparation-reserving"],"reason":"retained"}'
      write_snajpagent_inventory_fixture(fixture, reply, events:)
      error = assert_raises(DevWorkspaceHost::Error) do
        host.send(:with_transition_lock) { host.send(:validate_candidate_preparation!, host.candidate, prepared:) }
      end
      assert_equal('Cannot switch workspace packages while snajpagent session data is retained.', error.message)
      assert_equal(["shared
", "exclusive
"], File.readlines(events))
      refute(host.events.any? { |event| %i[configured sessions_quiesced profile_set].include?(event.first) })
    end
  end

  def test_snajpagent_inventory_ordinary_switch_and_exact_candidate
    [false, true].each do |from_candidate|
      with_transition_host do |host, paths|
        initial = make_package(paths.fetch(:root), 'inventory-source')
        profile = host.instance_variable_get(:@profile)
        FileUtils.mkdir_p(File.dirname(profile), mode: 0700)
        File.symlink(initial, profile)
        host.executing_package = host.candidate if from_candidate
        args = ['switch', '--source', paths.fetch(:source)]
        args << '--from-candidate' if from_candidate
        assert_equal(0, host.run('workspace-host', args), host.instance_variable_get(:@err).string)
        assert_equal(host.candidate, File.realpath(profile))
        assert(host.events.any? { |event| event.first == :profile_set })
      end
    end
  end

  def test_snajpagent_forward_recovery_requires_matching_readers_and_never_grants_rollback
    with_transition_host do |host, paths|
      source = make_package(paths.fetch(:root), 'inventory-forward-source')
      target = host.candidate
      profile = host.instance_variable_get(:@profile)
      FileUtils.mkdir_p(File.dirname(profile), mode: 0700)
      File.symlink(source, profile)
      host.executing_package = source
      entries = host.send(:registry).entries
      checks = []
      dispositions = {source => 'a' * 64, target => 'b' * 64}
      host.define_singleton_method(:scan_retained_snajpagent) do |registered, transition, mode, unregister:, recovery_reader: nil, **_options|
        raise 'inventory changed workspace' unless registered == entries
        if recovery_reader
          raise 'recovery requires transition exclusion' unless mode == 'exclusive' && transition.flock(File::LOCK_EX | File::LOCK_NB)
          checks << recovery_reader
          disposition = dispositions.fetch(recovery_reader)
          disposition == 'unknown' ? disposition : {registered.first.fetch('root') => disposition}
        else
          'retained'
        end
      end
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:require_no_retained_snajpagent!, entries, recovery_candidate: target)
      end
      assert_equal([source, target], checks)
      dispositions[target] = dispositions.fetch(source)
      assert_equal([entries.first.fetch('root')], host.send(:require_no_retained_snajpagent!, entries, recovery_candidate: target))
      host.send(:with_transition_lock) do
        assert_raises(DevWorkspaceHost::Error) { host.send(:require_no_retained_snajpagent!, entries, unregister: true) }
      end
      assert_raises(DevWorkspaceHost::Error) { host.send(:rollback, []) }
      assert_equal(source, File.realpath(profile))
      refute(host.events.any? { |event| %i[configured sessions_quiesced profile_set].include?(event.first) })

      # An ordinary forward comparison can select the retained app again
      # when its strict reader still agrees with the now-selected reader.
      File.unlink(profile)
      File.symlink(target, profile)
      host.executing_package = target
      checks.clear
      assert_equal([entries.first.fetch('root')], host.send(:require_no_retained_snajpagent!, entries, recovery_candidate: source))
      assert_equal([target, source], checks)

      # A rooted source whose strict reader refuses the new native cannot
      # serve as the next app until both readers can verify the archive.
      dispositions[source] = 'unknown'
      checks.clear
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:require_no_retained_snajpagent!, entries, recovery_candidate: source)
      end
      assert_equal([target, source], checks)
      assert_equal(target, File.realpath(profile))
    end
  end

  def test_snajpagent_inventory_refuses_old_or_malformed_reader
    with_transition_host do |host, paths|
      fixture = make_package(paths.fetch(:root), 'inventory-reader', empty_pi_state_root: host.instance_variable_get(:@state))
      host.executing_package = fixture
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:prepare_profile, ['--source', paths.fetch(:source)]) }
      assert_equal('Cannot switch workspace packages because the retained snajpagent state could not be verified.', error.message)
      write_snajpagent_inventory_fixture(fixture, '{"version":1,"version":1,"disposition":"absent","phases":[]}')
      assert_raises(DevWorkspaceHost::Error) { host.send(:prepare_profile, ['--source', paths.fetch(:source)]) }
      refute(host.events.any? { |event| %i[configured sessions_quiesced profile_set].include?(event.first) })
    end
  end

  def test_snajpagent_recovered_workspace_uses_the_retained_binding_reader
    with_transition_host do |host, _|
      workspace, path = write_snajpagent_retained_binding(host)
      bytes = File.binread(path)
      restore = DevWorkspaceHost::Host.instance_method(:restore_quiesced_sessions)
      host.send(:with_transition_lock) do
        [{}, {snajpagent_recovery: [File.dirname(workspace)]}].each do |options|
          failure = assert_raises(DevWorkspaceHost::Error) do
            restore.bind_call(host, [], package: host.candidate, **options)
          end
          assert_includes(failure.message, 'unsupported or invalid session backend binding')
        end
        restore.bind_call(host, [], package: host.candidate, snajpagent_recovery: [workspace])
        assert_equal(bytes, File.binread(path))
        File.write(path, JSON.generate(JSON.parse(bytes).merge('slug' => 'foreign')))
        failure = assert_raises(DevWorkspaceHost::Error) do
          restore.bind_call(host, [], package: host.candidate, snajpagent_recovery: [workspace])
        end
        assert_includes(failure.message, 'unsupported or invalid session backend binding')
      end
    end
  end

  def test_snajpagent_switch_with_cold_binding_restarts_and_completes
    [false, true].each do |fail_selection|
      with_transition_host do |host, paths|
        source = make_package(paths.fetch(:root), 'cold-binding-source')
        profile = host.instance_variable_get(:@profile)
        FileUtils.mkdir_p(File.dirname(profile), mode: 0o700)
        File.symlink(source, profile)
        host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
        workspace, path = write_snajpagent_retained_binding(host)
        use_snajpagent_stopped_inventory(host, workspace)
        use_real_snajpagent_selected_activation(host)
        host.fail_set_before_profile = fail_selection
        bytes = File.binread(path)

        status = host.run('workspace-host', ['switch', '--source', paths.fetch(:source)])
        if fail_selection
          assert_equal(1, status)
          assert_match(/error: injected pre-commit profile selection failure\n\z/, host.instance_variable_get(:@err).string)
          assert_equal(source, File.realpath(profile))
          refute_includes(host.events, [:consumers_restarted])
        else
          assert_equal(0, status, host.instance_variable_get(:@err).string)
          assert_equal(host.candidate, File.realpath(profile))
          assert_includes(host.events, [:consumers_restarted])
        end
        refute(File.exist?(host.send(:pending_codex_file)))
        assert_equal(bytes, File.binread(path))
      end
    end
  end

  def test_snajpagent_pending_reconcile_with_cold_binding
    with_snajpagent_pending_activation(restart: true) do |host, package, _, _|
      workspace, path = write_snajpagent_retained_binding(host)
      use_snajpagent_stopped_inventory(host, workspace)
      bytes = File.binread(path)

      host.send(:reconcile_codex, ['--pending-only'])
      assert_includes(host.events, [:consumers_restarted])
      assert_equal(package, File.realpath(host.instance_variable_get(:@profile)))
      refute(File.exist?(host.send(:pending_codex_file)))
      assert_equal(bytes, File.binread(path))
    end
  end

  def write_snajpagent_retained_binding(host)
    workspace = host.send(:registry).entries.first.fetch('root')
    state = host.instance_variable_get(:@state)
    directory = WorkspaceSessionBackends.binding_directory(state, workspace)
    FileUtils.mkdir_p(directory, mode: 0o700)
    path = File.join(directory, 'retained.json')
    binding = {
      'schema' => 1, 'backend' => 'snajpagent', 'backend_contract' => 1,
      'workspace' => workspace, 'slug' => 'retained', 'session_incarnation' => 'a' * 64,
      'creation_receipt_id' => 'b' * 64, 'revision' => 3, 'state' => 'ready',
      'conversations' => [{'address' => 'lead', 'incarnation' => 'c' * 64, 'state' => 'ready', 'native_id' => 'd' * 32}]
    }
    File.write(path, JSON.generate(binding), perm: 0o600)
    [workspace, path]
  end

  def use_snajpagent_stopped_inventory(host, workspace)
    restore = DevWorkspaceHost::Host.instance_method(:restore_quiesced_sessions)
    host.define_singleton_method(:restore_quiesced_sessions) { |sessions, **options| restore.bind_call(self, sessions, **options) }
    host.define_singleton_method(:scan_retained_snajpagent) do |entries, transition, mode, recovery_reader: nil, **|
      raise 'wrong inventory scope' unless entries.map { |entry| entry.fetch('root') } == [workspace]
      next 'retained' unless recovery_reader

      raise 'missing stopped inventory exclusion' unless mode == 'exclusive' && transition.flock(File::LOCK_EX | File::LOCK_NB)
      {workspace => 'a' * 64}
    end
  end

  def test_snajpagent_inventory_first_candidate_hop_and_restart_refusal
    [false, true].each do |restart|
      with_transition_host do |host, paths|
        initial = make_package(paths.fetch(:root), 'inventory-pre-fd-source')
        contract = File.join(initial, 'share/workspace-portal/runtime-contract.json')
        File.write(contract, JSON.generate(JSON.parse(File.read(contract)).reject { |key, _| key == 'activationTransitionFD' }))
        profile = host.instance_variable_get(:@profile)
        FileUtils.mkdir_p(File.dirname(profile), mode: 0700)
        File.symlink(initial, profile)
        host.executing_package = host.candidate
        same_codex = paths.fetch(:system_codex)
        host.instance_variable_get(:@env)['DEV_WORKSPACES_SYSTEM_CODEX'] = same_codex
        host.define_singleton_method(:active_codex) { same_codex }
        host.send(:registration_plans, package: initial).each do |entry, plan|
          host.send(:write_registration_marker, entry, same_codex, plan)
        end
        host.define_singleton_method(:codex_restart_required?) { |_, _, **| restart }
        host.define_singleton_method(:coordination_check_codex) { |*| raise 'first hop used predecessor-style compatibility probe' }
        host.define_singleton_method(:start_maintenance_switch) { |_| raise 'first hop attempted maintenance handoff' }
        args = ['switch', '--source', paths.fetch(:source), '--from-candidate']
        status = host.run('workspace-host', args)
        if restart
          assert_equal(1, status)
          assert_includes(host.instance_variable_get(:@err).string, 'no Codex restart')
          assert_equal(initial, File.realpath(profile))
          refute(host.events.any? { |event| %i[configured sessions_quiesced profile_set].include?(event.first) })
        else
          assert_equal(0, status, host.instance_variable_get(:@err).string)
          assert_equal(host.candidate, File.realpath(profile))
          assert(host.events.any? { |event| event.first == :profile_set })
          refute_includes(host.events, [:sessions_quiesced])
        end
      end
    end
  end

  def test_snajpagent_inventory_selected_activation_inherits_parent_exclusion
    with_transition_host do |host, paths|
      command = File.join(paths.fetch(:root), 'synthetic-selected-activation')
      lock = host.send(:transition_lock_file)
      File.write(command, <<~RUBY, perm: 0o700)
        #!#{RbConfig.ruby}
        exit 2 unless ARGV == ['_activate']
        fd = Integer(ENV.fetch('DEV_WORKSPACE_TRANSITION_LOCK_FD'), 10)
        exit 2 unless File.identical?("/proc/self/fd/#{'#{fd}'}", #{lock.inspect})
        locks = File.readlines("/proc/self/fdinfo/#{'#{fd}'}").map(&:split)
        exit 2 unless locks.any? { |fields| fields[2, 3] == %w[FLOCK ADVISORY WRITE] }
      RUBY
      transfer = DevWorkspaceHost::Host.instance_method(:activate_installed)
      host.send(:with_transition_lock) do |file|
        transfer.bind_call(host, command)
        File.open(file.path, File::RDWR) do |foreign|
          refute(foreign.flock(File::LOCK_SH | File::LOCK_NB), 'selected repeat released the parent exclusion')
        end
      end
    end
  end

  def test_snajpagent_inventory_activation_requires_exact_exclusive_descriptor
    with_transition_host do |host, _|
      entries = host.send(:registry).entries
      host.send(:with_transition_lock) do |file|
        host.instance_variable_set(:@inventory_transition, nil)
        host.instance_variable_set(:@inventory_lock_mode, nil)
        env = host.instance_variable_get(:@env)
        error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_no_retained_snajpagent!, entries, selected: true) }
        assert_includes(error.message, 'could not be verified')
        File.open(file.path, File::RDWR) do |wrong|
          env['DEV_WORKSPACE_TRANSITION_LOCK_FD'] = wrong.fileno.to_s
          assert_raises(DevWorkspaceHost::Error) { host.send(:require_no_retained_snajpagent!, entries, selected: true) }
        end
        env['DEV_WORKSPACE_TRANSITION_LOCK_FD'] = file.fileno.to_s
        host.send(:require_no_retained_snajpagent!, entries, selected: true)
      end
    end
  end

  def test_snajpagent_selected_recovery_cannot_take_a_temporary_inventory_lock
    with_transition_host do |host, _|
      package = host.candidate
      profile = host.instance_variable_get(:@profile)
      FileUtils.mkdir_p(File.dirname(profile), mode: 0o700)
      File.symlink(package, profile)
      workspace, = write_snajpagent_retained_binding(host)
      use_snajpagent_stopped_inventory(host, workspace)
      entries = host.send(:registry).entries

      # Unlocked preparation can take a temporary inventory lock. Selected
      # activation and reconciliation have to keep their existing exclusion.
      assert_equal([workspace], host.send(:require_no_retained_snajpagent!, entries, recovery_candidate: package))
      [{selected: true}, {reconcile: true}].each do |options|
        assert_raises(DevWorkspaceHost::Error) do
          host.send(:require_no_retained_snajpagent!, entries, recovery_candidate: package, **options)
        end
      end
    end
  end

  def with_snajpagent_pending_activation(restart:)
    with_transition_host do |host, paths|
      package = host.candidate
      codex = paths.fetch(:system_codex)
      profile = host.instance_variable_get(:@profile)
      FileUtils.mkdir_p(File.dirname(profile), mode: 0700)
      File.symlink(package, profile)
      host.send(:root_codex, restart ? paths.fetch(:old_codex) : codex, paths.fetch(:current_root))
      plans = host.send(:registration_plans, package:)
      plans.each do |entry, plan|
        actual = restart ? paths.fetch(:old_codex) : codex
        host.send(:write_registration_marker, entry, actual, plan)
      end
      host.send(:write_pending_codex_update, package, codex, plans)
      host.send(:with_transition_lock) do |file|
        env = host.instance_variable_get(:@env)
        env['DEV_WORKSPACE_TRANSITION_LOCK_FD'] = file.fileno.to_s
        env['DEV_WORKSPACE_ACTIVATION'] = '1'
        yield host, package, codex, plans
      end
    end
  end

  def test_snajpagent_inventory_selected_activation_keeps_exact_pending
    [false, true].each do |restart|
      with_snajpagent_pending_activation(restart:) do |host, _, _, _|
        path = host.send(:pending_codex_file)
        pending = File.binread(path)
        assert_equal(0, host.run('workspace-host', ['_activate']), host.instance_variable_get(:@err).string)
        assert_equal(restart, host.events.include?([:consumers_restarted]))
        assert(File.file?(path), 'selected activation retired the parent recovery target')
        assert_equal(pending, File.binread(path))
      end
    end
  end

  def test_snajpagent_inventory_pending_reconcile_checks_private_reader
    with_snajpagent_pending_activation(restart: false) do |host, package, _, _|
      path = host.send(:pending_codex_file)
      pending = File.binread(path)
      write_snajpagent_inventory_fixture(package, '{"version":1,"disposition":"unknown","phases":[],"reason":"unverified"}')
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:reconcile_codex, ['--pending-only']) }
      assert_equal('Cannot reconcile Codex because the host could not verify the retained snajpagent state.', error.message)
      assert_equal(pending, File.binread(path))
      refute(host.events.include?([:consumers_restarted]))
    end
  end

  def test_snajpagent_inventory_pending_reconcile_then_empty_recovery
    with_snajpagent_pending_activation(restart: false) do |host, package, _, _|
      path = host.send(:pending_codex_file)
      pending = File.binread(path)
      write_snajpagent_inventory_fixture(package, '{"version":1,"disposition":"unknown","phases":[],"reason":"unverified"}')
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:resume_services, []) }
      assert_equal('Cannot reconcile Codex because the host could not verify the retained snajpagent state.', error.message)
      refute_includes(host.events, [:configured])
      assert_equal(pending, File.binread(path))

      write_snajpagent_inventory_fixture(package, '{"version":1,"disposition":"absent","phases":[]}')
      host.send(:reconcile_codex, ['--pending-only'])
      refute(File.exist?(path))
      refute_includes(host.events, [:consumers_restarted])
      write_snajpagent_inventory_fixture(package, '{"version":1,"disposition":"unknown","phases":[],"reason":"unverified"}')
      host.send(:reconcile_codex, ['--pending-only'])
    end
  end

  def test_snajpagent_inventory_pending_owner_retirement
    [nil, :schema4, :provider, :missing, :replaced, :owner_lost].each do |fault|
      with_transition_host do |host, paths|
        target = host.candidate
        codex = paths.fetch(:system_codex)
        previous_codex = fault == :provider ? paths.fetch(:old_codex) : codex
        host.send(:root_codex, previous_codex, paths.fetch(:current_root))
        profile = host.instance_variable_get(:@profile)
        FileUtils.mkdir_p(File.dirname(profile), mode: 0700)
        File.symlink(target, profile)
        plans = host.send(:registration_plans, package: target)
        plans.each { |entry, plan| host.send(:write_registration_marker, entry, previous_codex, plan) }
        use_real_snajpagent_selected_activation(host)
        path = host.send(:pending_codex_file)
        custody = nil
        capture = host.method(:lock_pending_codex_update!)
        host.define_singleton_method(:lock_pending_codex_update!) do |expected, **options|
          locked = capture.call(expected, **options)
          custody = locked.first if options[:identity]
          locked
        end
        wait = host.method(:wait_for_codex_sockets)
        test = self
        pending = nil
        host.define_singleton_method(:wait_for_codex_sockets) do
          if custody && !pending
            pending = File.binread(path)
            before_timer = events.dup
            test.assert_equal(1, run('workspace-host', ['reconcile-codex', '--pending-only']), fault)
            test.assert_includes(@err.string, 'A workspace activation is already handling Codex reconciliation.')
            test.assert_equal(before_timer, events)
            test.assert_equal(pending, File.binread(path))
            case fault
            when :schema4
              test.write_snajpagent_inventory_fixture(target, '{"version":1,"disposition":"retained","phases":["preparation-reserving"],"reason":"retained"}')
            when :provider
              test.write_snajpagent_inventory_fixture(target, '{"version":1,"disposition":"unknown","phases":[],"reason":"unverified"}')
            when :missing
              File.unlink(path)
            when :replaced
              File.rename(path, path + '.prior')
              File.write(path, pending, perm: 0o600)
            when :owner_lost
              custody.close
              raise DevWorkspaceHost::Error, 'fixture interrupted during wait'
            end
          end
          wait.call
        end
        assert_equal(fault ? 1 : 0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]),
                     host.instance_variable_get(:@err).string)
        assert_equal(target, File.realpath(profile))
        assert_equal(fault == :provider, host.events.include?([:consumers_restarted]))
        assert(custody.closed?, 'exclusive pending custody leaked')
        if fault.nil? || fault == :missing
          refute(File.exist?(path))
        else
          assert_equal(pending, File.binread(path))
        end
        if fault == :owner_lost
          assert_equal(0, host.run('workspace-host', ['reconcile-codex', '--pending-only']))
          refute(File.exist?(path))
        end
        if %i[missing replaced].include?(fault)
          assert_includes(host.instance_variable_get(:@err).string, 'The pending target for Codex reconciliation has changed.')
        end
      end
    end
  end

  def test_snajpagent_inventory_registration_checks_prospective_registry
    with_transition_host do |host, paths|
      package = host.candidate
      codex = paths.fetch(:system_codex)
      profile = host.instance_variable_get(:@profile)
      FileUtils.mkdir_p(File.dirname(profile), mode: 0700)
      File.symlink(package, profile)
      host.send(:root_codex, codex, paths.fetch(:current_root))
      use_real_snajpagent_selected_activation(host)
      registry = host.send(:registry)
      original = File.binread(registry.path)
      existing = registry.entries.first.fetch('root')
      extra = make_workspace(paths.fetch(:root), 'extra')
      add = ['register', 'extra', extra, '--hostname', 'extra.example.test']
      replace = ['register', 'example-workspace', existing, '--hostname', 'replace.example.test', '--replace']
      retained = '{"version":1,"disposition":"retained","phases":["preparation-reserving"],"reason":"retained"}'
      absent = '{"version":1,"disposition":"absent","phases":[]}'
      unknown = '{"version":1,"disposition":"unknown","phases":[],"reason":"unverified"}'
      traces = File.join(paths.fetch(:root), 'registration-inventory-calls')
      [[add, extra, retained], [add, existing, unknown], [replace, existing, retained]].each do |args, root, reply|
        write_snajpagent_inventory_fixture(package, absent, per_workspace: {root => reply}, registry_trace: traces)
        assert_equal(1, host.run('workspace-host', args.dup))
        assert_equal(original, File.binread(registry.path))
        refute(host.events.any? { |event| %i[configured links_installed].include?(event.first) })
        assert_empty(Dir["#{File.dirname(registry.path)}/.registry*.tmp"])
      end
      assert_includes(File.readlines(traces).map { |line| JSON.parse(line) }.flat_map(&:last), extra)
      assert(File.readlines(traces).all? { |line| JSON.parse(line).first != registry.path })
      write_snajpagent_inventory_fixture(package, absent, registry_trace: traces)
      assert_equal(0, host.run('workspace-host', add), host.instance_variable_get(:@err).string)
      assert_equal(0, host.run('workspace-host', replace), host.instance_variable_get(:@err).string)
      assert_equal(['replace.example.test', 'extra.example.test'], host.send(:registry).entries.map { |entry| entry.fetch('hostname') })
      assert_includes(File.readlines(traces).map { |line| JSON.parse(line).first }, registry.path)
    end
  end

  def write_snajpagent_inventory_fixture(package, reply, events: nil, per_workspace: {}, registry_trace: nil)
    capture = "File.open(#{events.inspect}, 'a') { |file| file.puts mode }" if events
    File.write(File.join(package, 'bin/workspace-portal'), <<~RUBY)
      #!#{RbConfig.ruby}
      require 'json'
      exit 2 unless ARGV.shift(2) == %w[snajpagent-runtime retained-inventory]
      options = ARGV.each_slice(2).to_h
      mode = options.fetch('--lock-mode')
      expected = mode == 'exclusive' ? 'WRITE' : 'READ'
      locks = File.readlines('/proc/self/fdinfo/4').map(&:split)
      exit 2 unless locks.any? { |fields| fields[2, 3] == ['FLOCK', 'ADVISORY', expected] }
      exit 2 unless File.identical?('/proc/self/fd/4', options.fetch('--transition-lock'))
      exit 2 unless options.fetch('--package-root') == #{package.inspect}
      #{capture}
      require 'json'
      registry = options.fetch('--registry')
      entries = JSON.parse(File.binread(registry)).fetch('workspaces')
      exit 2 unless entries.any? { |entry| entry.values_at('name', 'root') == options.values_at('--workspace-name', '--workspace') }
      trace = #{registry_trace.inspect}
      File.open(trace, 'a') { |file| file.puts JSON.generate([registry, entries.map { |entry| entry.fetch('root') }]) } if trace
      puts(#{per_workspace.inspect}.fetch(options.fetch('--workspace'), #{reply.inspect}))
    RUBY
  end

  def with_snajpagent_provision_dispatch
    skip 'requires a non-root Linux owner with flock descriptors' unless RUBY_PLATFORM.include?('linux') && Process.uid.positive? && Process.uid == Process.euid

    Dir.mktmpdir('workspace-host-provision-test') do |directory|
      workspace = make_workspace(directory, 'workspace')
      registry = registry_at(directory)
      registry.register(name: 'example', root: workspace, hostname: 'example.test', aliases: [], replace: false)
      env = host_environment(directory, config: registry.path)
      package = make_package(directory, 'package')
      libexec = File.expand_path('../../libexec', __dir__)
      FileUtils.cp_r("#{libexec}/.", File.join(package, 'libexec'))
      File.write(File.join(package, 'share/workspace-portal/runtime-contract.json'), JSON.generate(DevWorkspaceHost::RUNTIME_CONTRACT))
      state = env.fetch('DEV_WORKSPACES_STATE')
      profile = env.fetch('DEV_WORKSPACES_PROFILE')
      authority = File.join(env.fetch('DEV_WORKSPACES_RUNTIME_DIR'), 'example', 'authority')
      FileUtils.mkdir_p(state, mode: 0o700)
      FileUtils.mkdir_p(authority, mode: 0o700)
      File.symlink(package, profile)
      env['DEV_WORKSPACE_TRANSITION_LOCK_FD'] = '4'
      capture = File.join(directory, 'child.jsonl')
      helper = File.join(package, 'bin/workspace-portal')
      File.write(helper, <<~RUBY)
        #!#{RbConfig.ruby}
        require 'json'
        if ARGV.first == 'maintenance-control'
          exit 2 unless JSON.parse(STDIN.read).fetch('action') == 'active'
          response = ENV.fetch('FIXTURE_MAINTENANCE_RESPONSE')
          File.open(response + '.reads', 'a') { |file| file.puts 'active' }
          puts File.binread(response)
          exit
        end
        exit 2 unless ARGV.shift(2) == %w[snajpagent-runtime provision-managed]
        locks = [4, 5].map do |fd|
          fields = File.readlines("/proc/self/fdinfo/\#{fd}").map(&:split)
          exit 2 unless fields.any? { |line| line[2, 3] == %w[FLOCK ADVISORY WRITE] }
          stat = File.stat("/proc/self/fd/\#{fd}")
          [stat.dev, stat.ino]
        end
        File.open(#{capture.inspect}, 'a') do |file|
          file.puts JSON.generate('args' => ARGV.each_slice(2).to_h, 'locks' => locks, 'stdin' => STDIN.read)
        end
        exit Integer(ENV.fetch('FIXTURE_CHILD_STATUS', '0'))
      RUBY
      File.open(File.join(state, 'transition.lock'), File::RDWR | File::CREAT, 0o600) do |transition|
        File.open(authority, File::RDONLY) do |creation|
          [transition, creation].each { |file| assert(file.flock(File::LOCK_EX | File::LOCK_NB)) }
          yield env, package, workspace, capture, transition, creation
        end
      end
    end
  end

  def run_snajpagent_provision_dispatch(env, package, args, descriptors, input: '', runner: nil)
    script = File.join(package, 'libexec/workspace-host')
    executable = runner ? ['-e', "load ARGV.shift\n#{runner}", '--', script] : [script]
    Open3.capture3(env, RbConfig.ruby, *executable, 'provision-snajpagent', *args,
                   stdin_data: input, close_others: true, **descriptors)
  end

  def assert_snajpagent_parent_exclusion(*files)
    files.each do |owner|
      File.open(owner.path, File::RDONLY) do |other|
        refute(other.flock(File::LOCK_EX | File::LOCK_NB), "parent lost #{owner.path}")
      end
    end
  end

  def test_snajpagent_provision_dispatch_preserves_descriptors_and_child_result
    with_snajpagent_provision_dispatch do |env, package, workspace, capture, transition, creation|
      state = env.fetch('DEV_WORKSPACES_STATE')
      profile = env.fetch('DEV_WORKSPACES_PROFILE')
      %w[create verify-read].each do |phase|
        create = phase == 'create'
        declaration = {'schema' => create ? 1 : 3, 'state_root' => File.join(state, 'native')}
        declaration['gateway_turns'] = 'read' unless create
        input = JSON.generate('decision' => create ? 'first-use' : 'created', 'attempt' => 'same-attempt',
                              'phase' => phase, 'uid' => Process.uid, 'name' => 'example', 'workspace' => workspace,
                              'state_root' => state, 'package' => package, 'declaration' => declaration) + "\n"
        output, error, status = run_snajpagent_provision_dispatch(env, package, ['example', phase], {4 => transition, 5 => creation}, input:)
        assert(status.success?, error)
        assert_empty(output)
        assert_empty(error)
        child = JSON.parse(File.readlines(capture).last)
        assert_equal(input, child.fetch('stdin'))
        assert_equal([transition, creation].map { |file| [file.stat.dev, file.stat.ino] }, child.fetch('locks'))
        profile_stat = File.lstat(profile)
        token = [profile_stat.dev, profile_stat.ino, profile_stat.ctime.to_i, profile_stat.ctime.nsec,
                 profile_stat.mtime.to_i, profile_stat.mtime.nsec, File.readlink(profile)]
        assert_equal({
                       '--workspace' => workspace, '--workspace-name' => 'example',
                       '--registry' => env.fetch('DEV_WORKSPACES_CONFIG'), '--state-root' => state,
                       '--package-root' => package, '--host-profile' => profile,
                       '--transition-lock' => transition.path, '--lock-mode' => 'exclusive',
                       '--profile-identity' => JSON.generate(token), '--phase' => phase, '--authority-dir' => creation.path
                     }, child.fetch('args'))
        assert_snajpagent_parent_exclusion(transition, creation)
      end
      assert_equal(2, File.readlines(capture).length)

      _, _, failed = run_snajpagent_provision_dispatch(env.merge('FIXTURE_CHILD_STATUS' => '9'), package,
                                                      %w[example verify-read], {4 => transition, 5 => creation})
      assert_equal(9, failed.exitstatus)
      assert_snajpagent_parent_exclusion(transition, creation)
      refute(File.exist?(File.join(state, 'portal')))
    end
  end

  def test_snajpagent_provision_dispatch_refuses_before_exec
    with_snajpagent_provision_dispatch do |env, package, workspace, capture, transition, creation|
      descriptors = {4 => transition, 5 => creation}
      lock_error = "requires the parent's exclusive transition and creation locks"
      check = lambda do |args, expected, child_env: env, fds: descriptors, runner: nil|
        output, error, status = run_snajpagent_provision_dispatch(child_env, package, args, fds, runner:)
        assert_equal(1, status.exitstatus, error)
        assert_includes(error, expected)
        assert_empty(output)
        refute(File.exist?(capture))
        refute(File.exist?(File.join(env.fetch('DEV_WORKSPACES_STATE'), 'portal')))
        assert_snajpagent_parent_exclusion(transition, creation)
      end
      check.call(%w[example write], 'Usage:')
      check.call(%w[unregistered create], 'workspace is not registered')
      check.call(%w[example create], lock_error, child_env: env.merge('DEV_WORKSPACE_TRANSITION_LOCK_FD' => '6'),
                 fds: {6 => transition, 5 => creation})
      check.call(%w[example create], lock_error, fds: {4 => transition})
      File.open(transition.path, File::RDONLY) do |contender|
        check.call(%w[example create], lock_error, fds: {4 => contender, 5 => creation})
      end
      File.open(creation.path, File::RDONLY) do |contender|
        check.call(%w[example verify-read], lock_error, fds: {4 => transition, 5 => contender})
      end

      locks = File.join(workspace, 'worktrees', '.locks')
      FileUtils.mkdir_p(locks)
      journal = File.join(locks, 'fixture.start.json')
      File.write(journal, '{}')
      check.call(%w[example create], 'blocked by unfinished session operations')
      File.unlink(journal)

      # Replace the profile with a new link to the same generation after the lifecycle check.
      check.call(%w[example create], 'scope changed before dispatch', runner: <<~RUBY)
        DevWorkspaceHost::Host.prepend(Module.new do
          def require_no_unfinished_lifecycle_operations!(...)
            super
            target = File.readlink(@profile)
            File.rename(@profile, @profile + '.previous')
            File.symlink(target, @profile)
          end
        end)
        exit DevWorkspaceHost::Host.new.run('workspace-host', ARGV)
      RUBY
      profile = env.fetch('DEV_WORKSPACES_PROFILE')
      File.unlink(profile)
      File.symlink(File.dirname(package), profile)
      check.call(%w[example verify-read], 'superseded package generation')
    end
  end

  def test_snajpagent_provision_dispatch_refuses_unfinished_maintenance_even_for_its_owner
    with_snajpagent_provision_dispatch do |env, package, workspace, capture, transition, creation|
      state = env.fetch('DEV_WORKSPACES_STATE')
      operation = '12345678-1234-1234-1234-123456789abc'
      directory = File.join(state, 'maintenance')
      FileUtils.mkdir_p(directory, mode: 0o700)
      pointer = File.join(directory, 'active.json')
      pointer_bytes = JSON.generate('profile' => env.fetch('DEV_WORKSPACES_PROFILE'), 'operationId' => operation)
      File.write(pointer, pointer_bytes, perm: 0o600)
      response = File.join(directory, 'fixture-response')
      publish = lambda do |phase|
        File.write(response, JSON.generate('schema' => 1, 'status' => 'active',
                                          'operation' => {'operationId' => operation, 'phase' => phase}))
      end
      publish.call('activating')
      owner_env = env.merge('DEV_WORKSPACE_ACTIVATION' => '1', 'DEV_WORKSPACE_MAINTENANCE_ACTIVATION' => operation,
                            'DEV_WORKSPACE_NAME' => 'example', 'DEV_SESSION_WORKSPACE' => workspace,
                            'DEV_WORKSPACE_CODEX_HOME' => nil,
                            'FIXTURE_MAINTENANCE_RESPONSE' => response)
      descriptors = {4 => transition, 5 => creation}

      %w[create verify-read].each do |phase|
        output, error, status = run_snajpagent_provision_dispatch(owner_env, package, ['example', phase], descriptors)
        refute(File.exist?(capture), "#{phase} reached the provisioning child during maintenance")
        assert_equal(1, status.exitstatus, error)
        assert_includes(error, 'workspace maintenance must finish or recover before another transition')
        assert_empty(output)
        refute(File.exist?(File.join(state, 'portal')))
        refute(File.exist?(File.join(state, 'snajpagent')))
        assert_equal(pointer_bytes, File.binread(pointer))
        assert_snajpagent_parent_exclusion(transition, creation)
      end
      assert_equal(%w[active active], File.readlines(response + '.reads', chomp: true))

      # The ordinary lifecycle guard still grants its existing owner exemption.
      _, error, status = run_snajpagent_provision_dispatch(owner_env, package, [], descriptors, runner: <<~RUBY)
        DevWorkspaceHost::Host.new.send(:require_no_unfinished_lifecycle_operations!, operation: 'maintenance activation recovery')
      RUBY
      assert(status.success?, error)
      refute(File.exist?(capture))

      publish.call('complete')
      _, error, status = run_snajpagent_provision_dispatch(owner_env, package, %w[example verify-read], descriptors)
      assert(status.success?, error)
      assert_equal(1, File.readlines(capture).length)
      assert_snajpagent_parent_exclusion(transition, creation)
    end
  end

  def assert_session_backend_refuses_before_transition_effects(backend, message)
    with_transition_host do |host, paths|
      entry = host.send(:registry).entries.first
      workspace = entry.fetch('root')
      binding = session_backend_binding_fixture(workspace)
      binding['backend'] = backend
      directory = WorkspaceSessionBackends.binding_directory(host.instance_variable_get(:@state), workspace)
      FileUtils.mkdir_p(directory, mode: 0700)
      path = File.join(directory, 'example.json')
      bytes = JSON.generate(binding)
      File.write(path, bytes, mode: 'w', perm: 0600)
      contract_path = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path)).merge(session_backend_target_contract)
      File.write(contract_path, JSON.generate(contract))
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:prepare_profile, ['--source', paths.fetch(:source)]) }
      assert_includes(error.message, message)
      assert_equal(bytes, File.binread(path))
      refute(File.exist?(host.instance_variable_get(:@profile)))
      refute_includes(host.events, [:sessions_quiesced])
      refute_includes(host.events, [:configured])
      binding['revision'] = 1.0
      File.write(path, JSON.generate(binding))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate) }
    end
  end

  def test_session_backend_receipt_before_binding_and_retained_ready_journal_refuse
    with_transition_host do |host, paths|
      entry = host.send(:registry).entries.first
      state = host.instance_variable_get(:@state)
      receipt, journal = WorkspaceSessionBackends.creation_paths(state, entry.fetch('root'), 'example')
      [receipt, journal].each do |path|
        FileUtils.mkdir_p(File.dirname(path), mode: 0700)
        bytes = JSON.generate('schema' => 4, 'state' => 'ready', 'slug' => 'example')
        File.write(path, bytes, mode: 'w', perm: 0600)
        assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate) }
        assert_equal(bytes, File.binread(path))
        # Current candidate preflight must also reject a schema integer with
        # an incomplete record before reaching the compatibility checker.
        # The actual predecessor entry-point witness is retained separately.
        candidate = host.candidate
        host.define_singleton_method(:package_root) { candidate }
        error = assert_raises(DevWorkspaceHost::Error) do
          host.send(:prepare_profile, ['--source', paths.fetch(:source), '--from-candidate'], from_candidate: true)
        end
        assert_match(/Pi|creation/, error.message)
        assert_equal(bytes, File.binread(path))
        File.unlink(path)
      end
      refute(File.exist?(host.instance_variable_get(:@profile)))
      refute_includes(host.events, [:sessions_quiesced])
      refute_includes(host.events, [:configured])
    end
  end

  def test_pi_creation_compatible_target_checks_durable_proof_without_runtime
    with_transition_host do |host, _paths|
      workspace = host.send(:registry).entries.first.fetch('root')
      state = host.instance_variable_get(:@state)
      records = pi_creation_records(workspace)
      paths = write_pi_creation_records(state, workspace, records, receipt: false)
      # Model the owning disk-only reader's original settled runtime projection;
      # this fixture still opens no native runtime or host helper.
      host.team_preflight_output = JSON.generate(
        'schema' => 3, 'required' => false, 'sessions' => [], 'piPreparations' => [],
        'piRuntimes' => [{'session' => {'workspace' => workspace, 'slug' => records[:binding].fetch('slug'),
          'incarnation' => records[:binding].fetch('session_incarnation')},
          'generation' => records[:journal].fetch('native_generation'), 'phase' => 'starting'}]
      )
      contract_path = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path)).merge(session_backend_target_contract)
      File.write(contract_path, JSON.generate(contract))
      before = paths.to_h { |key, path| [key, File.binread(path)] }
      host.send(:require_compatible_session_backends!, host.candidate)
      paths.each { |key, path| assert_equal(before.fetch(key), File.binread(path)) }
      %w[piCreationSchema runtimeAuthoritySchema sessionBackendBindingPolicy].each do |key|
        File.write(contract_path, JSON.generate(contract.reject { |name, _| name == key }))
        assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate) }
      end
      File.write(contract_path, JSON.generate(contract))
      File.unlink(paths.fetch(:completion))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate) }
    end
  end

  def test_pi_creation_receipt_before_binding_blocks_current_entry_before_effects
    with_transition_host do |host, paths|
      workspace = host.send(:registry).entries.first.fetch('root')
      records = pi_creation_records(workspace, ready: false)
      receipt_path = WorkspaceSessionBackends.creation_paths(host.instance_variable_get(:@state), workspace, 'example').first
      FileUtils.mkdir_p(File.dirname(receipt_path), mode: 0700)
      File.write(receipt_path, JSON.generate(records[:receipt]), mode: 'w', perm: 0600)
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:prepare_profile, ['--source', paths.fetch(:source)]) }
      assert_match(/Pi/, error.message)
      refute_includes(host.events, [:sessions_quiesced])
      refute_includes(host.events, [:configured])
    end
  end

  def test_pi_creation_current_guard_refuses_cross_record_and_orphan_projection
    with_transition_host do |host, _paths|
      entry = host.send(:registry).entries.first
      workspace = entry.fetch('root')
      state = host.instance_variable_get(:@state)
      records = pi_creation_records(workspace)
      paths = write_pi_creation_records(state, workspace, records)
      contract_path = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      File.write(contract_path, JSON.generate(JSON.parse(File.read(contract_path)).merge(session_backend_target_contract)))
      [:intent, :journal, :completion].each do |key|
        original = File.binread(paths.fetch(key))
        value = JSON.parse(original)
        value[key == :completion ? 'initialSubmissionDigest' : 'session_incarnation'] = 'wrong'
        File.write(paths.fetch(key), JSON.generate(value))
        assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate) }
        File.write(paths.fetch(key), original)
      end
      runtime = host.send(:instance_runtime, entry).fetch(:authority)
      FileUtils.mkdir_p(runtime, mode: 0700)
      orphan = {'schema' => 2, 'backend' => 'pi', 'backend_contract' => 1, 'workspace' => workspace, 'slug' => 'orphan',
        'session_incarnation' => 'a' * 64, 'binding_revision' => 1, 'generation' => 'e' * 64, 'state' => 'ready'}
      File.write(File.join(runtime, 'orphan.json'), JSON.generate(orphan), mode: 'w', perm: 0600)
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate) }
    end
  end

  def session_backend_target_contract
    {'sessionBackendBindingSchema' => 1, 'sessionBackendBindingPolicy' => 1,
     'runtimeAuthoritySchema' => 2, 'piCreationSchema' => 4}
  end

  def session_backend_binding_fixture(workspace)
    {'schema' => 1, 'backend' => 'pi', 'backend_contract' => 1,
     'workspace' => workspace, 'slug' => 'example', 'session_incarnation' => 'a' * 64,
     'creation_receipt_id' => 'receipt', 'revision' => 1, 'state' => 'ready',
     'conversations' => [{'address' => 'lead', 'incarnation' => 'b' * 64, 'state' => 'ready', 'native_id' => 'pi-session'}]}
  end

  def test_coordination_record_io_errors_refuse_preparation_and_activation
    with_transition_host do |host, paths|
      candidate = host.candidate
      share = File.join(candidate, 'share/dev-workspace')
      File.write(File.join(share, 'coordination-contract.json'), JSON.generate(WorkspaceCoordination::CONTRACT))
      File.write(File.join(share, 'claim-contract.json'), JSON.generate(WorkspaceCoordination::CLAIM_CONTRACT))
      File.write(File.join(share, 'machine-claim-contract.json'), JSON.generate(WorkspaceCoordination::MACHINE_CLAIM_CONTRACT))
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])
      store = host.send(:coordination_store)
      WorkspaceCoordination.atomic(File.join(store.root, 'ledger.json'), store.empty)
      WorkspaceCoordination.atomic(File.join(store.root, 'claims.json'), {'schema' => 2, 'claims' => {}})
      store.require_compatible!(candidate)
      records = %w[claims.json ledger.json].map { |name| File.join(store.root, name) }
      before = records.to_h { |path| [path, File.binread(path)] }
      [[:lstat, records[0], Errno::EACCES], [:lstat, records[1], Errno::EIO],
       [:binread, records[0], Errno::EIO], [:binread, records[1], Errno::EACCES]].each do |method, unreadable, failure|
        original = File.method(method)
        File.define_singleton_method(method) do |path, *arguments, **options|
          raise failure, path if path == unreadable
          original.call(path, *arguments, **options)
        end
        begin
          [-> { host.send(:prepare_profile, ['--source', paths.fetch(:source)]) },
           -> { host.send(:activate_candidate, candidate, prepared:) }].each do |operation|
            error = assert_raises(WorkspaceCoordination::Error, &operation)
            assert_equal(5, error.code)
            assert_includes(error.message, 'cannot read coordination state:')
            cause = error
            cause = cause.cause while cause.is_a?(WorkspaceCoordination::Error) && cause.cause
            assert_kind_of(failure, cause)
          end
          errors = StringIO.new
          environment = host.instance_variable_get(:@env).merge('DEV_WORKSPACE_ACTIVATION' => '1')
          refute(File.exist?(host.instance_variable_get(:@profile)))
          environment = install_source_profile(environment, package: candidate)
          activation = ActivationGuardHost.new(package: candidate, env: environment, out: StringIO.new, err: errors)
          profile = activation.send(:profile_link_token)
          with_inherited_activation_transition(activation) do
            assert_equal(5, activation.run('workspace-host', ['_activate']))
          end
          refute(activation.configured)
          assert_includes(errors.string, 'cannot read coordination state:')
          assert_equal(profile, activation.send(:profile_link_token))
          File.unlink(environment.fetch('DEV_WORKSPACES_PROFILE'))
          refute_includes(host.events, [:sessions_quiesced])
          refute_includes(host.events, [:configured])
        ensure
          File.define_singleton_method(method, original)
        end
        before.each { |path, bytes| assert_equal(bytes, File.binread(path)) }
      end
    end
  end

  def test_transactional_submission_store_requires_reader_and_policy_support
    with_transition_host do |host, paths|
      candidate = make_package(paths.fetch(:root), 'submission-store')
      state = File.join(host.instance_variable_get(:@state), 'submissions', 'scope.sqlite')
      FileUtils.mkdir_p(File.dirname(state))
      File.binwrite(state, 'retained database bytes')
      contract_path = File.join(candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path))
      %w[submissionStoreSchema submissionStorePolicy].each { |field| contract[field] = 1 }
      %w[submissionStoreSchema submissionStorePolicy].each do |field|
        [nil, false, true, 0, 2, '1', 1.0].each do |unsupported|
          value = contract.merge(field => unsupported)
          File.write(contract_path, JSON.generate(value))
          assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_recovery!, candidate) }
          assert_equal('retained database bytes', File.binread(state))
        end
      end
      File.write(contract_path, JSON.generate(contract))
      host.send(:require_compatible_session_recovery!, candidate)
    end
  end

  def test_retry_policy_presence_requires_exact_integer_capability_without_parsing_payloads
    with_transition_host do |host, paths|
      candidate = make_package(paths.fetch(:root), 'session-retry-policy')
      record = retry_policy_record(host)
      payloads = ['', '{malformed', 'x' * (1024 * 1024 + 1), JSON.generate('schema' => 1, 'workspace' => 'wrong'), JSON.generate('schema' => 2)]
      payloads.each do |payload|
        File.binwrite(record, payload)
        [nil, false, true, 0, 2, '1', 1.0].each do |capability|
          set_retry_policy_capability(candidate, capability)
          error = assert_raises(DevWorkspaceHost::Error) do
            host.send(:require_compatible_session_recovery!, candidate)
          end
          assert_includes(error.message, 'session-wide automatic retry policy')
        end
        set_retry_policy_capability(candidate, 1)
        host.send(:require_compatible_session_recovery!, candidate)
        assert_equal(payload, File.binread(record), 'capability inspection changed policy bytes')
      end
      refute(File.exist?(File.join(host.instance_variable_get(:@state), 'turn-retries')))
    end
  end

  def test_retry_policy_absence_and_lock_or_temporary_files_preserve_compatibility
    with_transition_host do |host, paths|
      candidate = host.candidate
      host.send(:require_compatible_session_recovery!, candidate)
      directory = File.dirname(retry_policy_record(host, create: false))
      FileUtils.mkdir_p(File.join(directory, 'empty'))
      files = %w[session.json.lock session.json.tmp .session.tmp].map { |name| File.join(directory, name) }
      files.each { |path| File.binwrite(path, 'retained temporary state') }
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      files.each { |path| assert_equal('retained temporary state', File.binread(path)) }
    end
  end

  def test_retry_policy_inventory_errors_are_not_absence
    with_transition_host do |host, paths|
      candidate = make_package(paths.fetch(:root), 'policy-inspection')
      set_retry_policy_capability(candidate, 1)
      root = File.join(host.instance_variable_get(:@state), 'turn-retry-policy')
      FileUtils.mkdir_p(root)
      nested = File.dirname(retry_policy_record(host, create: false))
      FileUtils.mkdir_p(nested)
      original_children = Dir.method(:children)
      [root, nested].each do |unreadable|
        Dir.define_singleton_method(:children) do |directory|
          raise Errno::EACCES, directory if directory == unreadable

          original_children.call(directory)
        end
        begin
          error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_recovery!, candidate) }
          assert_includes(error.message, 'cannot inspect session retry policy state')
        ensure
          Dir.define_singleton_method(:children, original_children)
        end
      end
      FileUtils.rm_rf(root)
      File.binwrite(root, 'not a directory')
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_recovery!, candidate) }
      assert_equal('not a directory', File.binread(root))
    end
  end

  def test_retry_policy_missing_candidate_contract_refuses_without_changing_state
    with_transition_host do |host, paths|
      candidate = make_package(paths.fetch(:root), 'missing-policy-contract')
      record = retry_policy_record(host)
      File.binwrite(record, 'private retained policy')
      File.unlink(File.join(candidate, 'share/workspace-portal/runtime-contract.json'))
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_recovery!, candidate) }
      assert_includes(error.message, 'no readable session retry policy contract')
      assert_equal('private retained policy', File.binread(record))
    end
  end

  def test_retry_policy_capability_does_not_replace_the_legacy_retry_guard
    with_transition_host do |host, paths|
      candidate = make_package(paths.fetch(:root), 'both-retry-contracts')
      policy = retry_policy_record(host)
      File.binwrite(policy, '{}')
      set_retry_policy_capability(candidate, 1)
      legacy = File.join(host.instance_variable_get(:@state), 'turn-retries', 'workspace', 'session', 'thread.json')
      FileUtils.mkdir_p(File.dirname(legacy))
      File.binwrite(legacy, legacy_retry_marker_payload)
      File.chmod(0600, legacy)
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_recovery!, candidate) }
      assert_includes(error.message, 'automatic turn retry state')
      path = File.join(candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(path)).merge('turnRetryStateSchema' => 1, 'turnRetryManagedTurnProof' => 1, 'turnRetryEvidenceSQLite' => 1)
      File.write(path, JSON.generate(contract))
      host.send(:require_compatible_session_recovery!, candidate)
      set_retry_policy_capability(candidate, 2)
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_recovery!, candidate) }
      assert_includes(error.message, 'session-wide automatic retry policy')
      assert_equal('{}', File.binread(policy))
      assert_equal(legacy_retry_marker_payload, File.binread(legacy))
    end
  end

  def test_retry_policy_blocks_selected_preparation_and_preserves_the_selected_profile
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      selected = File.realpath(host.instance_variable_get(:@profile))
      configured = host.events.count { |event| event == [:configured] }
      host.candidate = make_package(paths.fetch(:root), 'without-policy-support')
      record = retry_policy_record(host)
      File.binwrite(record, 'retained policy')

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_includes(host.instance_variable_get(:@err).string, 'session-wide automatic retry policy')
      assert_equal(selected, File.realpath(host.instance_variable_get(:@profile)))
      assert_equal(configured, host.events.count { |event| event == [:configured] })
      assert_equal('retained policy', File.binread(record))

      set_retry_policy_capability(host.candidate, 1)
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(File.realpath(host.candidate), File.realpath(host.instance_variable_get(:@profile)))
      assert_equal('retained policy', File.binread(record), 'compatible selection changed Go-owned state')
    end
  end

  def test_retry_policy_created_after_preparation_is_rechecked_before_selection
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])
      record = retry_policy_record(host)
      File.binwrite(record, 'policy created after preparation')
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:activate_candidate, host.candidate, prepared:) }
      assert_includes(error.message, 'session-wide automatic retry policy')
      refute(File.exist?(host.instance_variable_get(:@profile)))
      refute_includes(host.events, [:sessions_quiesced])
      refute_includes(host.events, [:configured])
      assert_equal('policy created after preparation', File.binread(record))
    end
  end

  def test_retry_policy_candidate_self_activation_cannot_bypass_the_guard
    with_transition_host do |host, paths|
      candidate = make_package(paths.fetch(:root), 'candidate-without-policy-support')
      record = retry_policy_record(host)
      File.binwrite(record, 'retained before candidate activation')
      error_output = StringIO.new
      environment = host.instance_variable_get(:@env).merge('DEV_WORKSPACE_ACTIVATION' => '1')
      environment = install_source_profile(environment, package: candidate)
      activation = ActivationGuardHost.new(package: candidate, env: environment, out: StringIO.new, err: error_output)
      with_inherited_activation_transition(activation) do
        assert_equal(1, activation.run('workspace-host', ['_activate']))
      end
      refute(activation.configured)
      assert_includes(error_output.string, 'session-wide automatic retry policy')
      assert_equal('retained before candidate activation', File.binread(record))
    end
  end

  def legacy_retry_marker_payload
    JSON.generate('schema' => 3, 'scope' => {'workspace' => '/workspace', 'slug' => 'session', 'root' => 'root', 'thread' => 'thread', 'socket' => '/runtime/codex.sock'},
      'source' => 'empty', 'ready' => false)
  end

  def test_provider_fallback_marker_requires_capability_and_preserves_legacy_support
    with_transition_host do |host, paths|
      candidate = make_package(paths.fetch(:root), 'fallback-marker-contract')
      contract_path = File.join(candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path)).merge('turnRetryStateSchema' => 1, 'turnRetryManagedTurnProof' => 1, 'turnRetryEvidenceSQLite' => 1)
      contract.delete('turnRetryProviderFallback')
      File.write(contract_path, JSON.generate(contract))
      record = File.join(host.instance_variable_get(:@state), 'turn-retries', 'workspace', 'session', 'thread.json')
      FileUtils.mkdir_p(File.dirname(record))
      marker = JSON.parse(legacy_retry_marker_payload)
      File.write(record, JSON.generate(marker), perm: 0600)
      host.send(:require_compatible_turn_retries!, candidate)
      marker['providerFallback'] = 1
      [false, true].each do |ready|
        marker['ready'] = ready
        bytes = JSON.generate(marker)
        File.write(record, bytes)
        assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_turn_retries!, candidate) }
        [nil, 0, 2, 1.0, true, '1'].each do |unsupported|
          File.write(contract_path, JSON.generate(contract.merge('turnRetryProviderFallback' => unsupported)))
          assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_turn_retries!, candidate) }
        end
        File.write(contract_path, JSON.generate(contract.merge('turnRetryProviderFallback' => 1)))
        host.send(:require_compatible_turn_retries!, candidate)
        assert_equal bytes, File.binread(record)
        File.write(contract_path, JSON.generate(contract))
      end
      File.write(contract_path, JSON.generate(contract.merge('turnRetryProviderFallback' => 1)))
      malformed = [marker.merge('extra' => true), marker.merge('source' => 'unknown'), marker.merge('ready' => nil), marker.merge('scope' => marker['scope'].merge('endpoint' => '/unexpected'))]
      malformed += [nil, 0, 2, 1.0, '1'].map { |flag| marker.merge('providerFallback' => flag) }
      malformed.each do |value|
        bytes = JSON.generate(value)
        File.write(record, bytes)
        assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_turn_retries!, candidate) }
        assert_equal bytes, File.binread(record)
      end
      File.write(record, '{')
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_turn_retries!, candidate) }
    end
  end

  def test_retry_records_require_a_compatible_forward_package
    with_transition_host do |host, paths|
      candidate = make_package(paths.fetch(:root), 'retry-contract')
      contract_path = File.join(candidate, 'share/workspace-portal/runtime-contract.json')
      record = File.join(host.instance_variable_get(:@state), 'turn-retries', 'workspace', 'session', 'thread.json')
      host.send(:require_compatible_session_recovery!, candidate)
      FileUtils.mkdir_p(File.dirname(record), mode: 0o700)
      File.write(record, legacy_retry_marker_payload, perm: 0o600)
      error = assert_raises(DevWorkspaceHost::Error) do
        host.send(:require_compatible_session_recovery!, candidate)
      end
      assert_includes(error.message, 'automatic turn retry state')
      contract = JSON.parse(File.read(contract_path))
      contract['turnRetryStateSchema'] = 1
      File.write(contract_path, JSON.generate(contract))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_recovery!, candidate) }
      contract['turnRetryManagedTurnProof'] = 1
      contract['turnRetryEvidenceSQLite'] = 1
      File.write(contract_path, JSON.generate(contract))
      host.send(:require_compatible_session_recovery!, candidate)
      [nil, 0, 2, 1.0, true, '1'].each do |incapable|
        contract['turnRetryManagedTurnProof'] = incapable
        File.write(contract_path, JSON.generate(contract))
        assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_recovery!, candidate) }
        assert_equal(legacy_retry_marker_payload, File.binread(record))
      end
      contract['turnRetryManagedTurnProof'] = 1
      contract['turnRetryEvidenceSQLite'] = 1
      [nil, 0, 2, 1.0, true, '1'].each do |incapable|
        contract['turnRetryEvidenceSQLite'] = incapable
        File.write(contract_path, JSON.generate(contract))
        assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_recovery!, candidate) }
        assert_equal(legacy_retry_marker_payload, File.binread(record))
      end
      contract['turnRetryEvidenceSQLite'] = 1
      contract['turnRetryStateSchema'] = 2
      File.write(contract_path, JSON.generate(contract))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_recovery!, candidate) }
      assert(File.exist?(record), 'transition inspection removed retained retry state')
    end
  end

  def test_managed_turn_proof_requires_both_capabilities_before_preparation_or_activation
    with_transition_host do |host, paths|
      candidate = host.candidate
      contract_path = File.join(candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path)).merge('turnRetryStateSchema' => 1)
      contract.delete('turnRetryManagedTurnProof')
      File.write(contract_path, JSON.generate(contract))
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])
      record = File.join(host.instance_variable_get(:@state), 'turn-retries', 'workspace', 'session', 'thread.json')
      FileUtils.mkdir_p(File.dirname(record))
      ['', '{malformed', JSON.generate('schema' => 1, 'phase' => 'cancelled'), JSON.generate('schema' => 2)].each do |payload|
        File.binwrite(record, payload)
        File.chmod(0600, record)
        error = assert_raises(DevWorkspaceHost::Error) { host.send(:prepare_profile, ['--source', paths.fetch(:source)]) }
        assert_includes(error.message, 'automatic turn retry state')
        error = assert_raises(DevWorkspaceHost::Error) { host.send(:activate_candidate, candidate, prepared:) }
        assert_includes(error.message, 'automatic turn retry state')
        refute(File.exist?(host.instance_variable_get(:@profile)))
        refute_includes(host.events, [:sessions_quiesced])
        refute_includes(host.events, [:configured])
        assert_equal(payload, File.binread(record))
      end
      contract['turnRetryManagedTurnProof'] = 1
      contract['turnRetryEvidenceSQLite'] = 1
      File.write(contract_path, JSON.generate(contract))
      host.send(:require_compatible_session_recovery!, candidate)
      assert_equal(JSON.generate('schema' => 2), File.binread(record))
    end
  end

  def test_managed_turn_proof_candidate_self_activation_cannot_bypass_guard
    with_transition_host do |host, paths|
      candidate = make_package(paths.fetch(:root), 'without-managed-turn-proof')
      path = File.join(candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(path)).merge('turnRetryStateSchema' => 1)
      contract.delete('turnRetryManagedTurnProof')
      File.write(path, JSON.generate(contract))
      record = File.join(host.instance_variable_get(:@state), 'turn-retries', 'workspace', 'session', 'thread.json')
      FileUtils.mkdir_p(File.dirname(record))
      File.binwrite(record, legacy_retry_marker_payload)
      File.chmod(0600, record)
      errors = StringIO.new
      environment = host.instance_variable_get(:@env).merge('DEV_WORKSPACE_ACTIVATION' => '1')
      environment = install_source_profile(environment, package: candidate)
      activation = ActivationGuardHost.new(package: candidate, env: environment, out: StringIO.new, err: errors)
      with_inherited_activation_transition(activation) do
        assert_equal(1, activation.run('workspace-host', ['_activate']))
      end
      refute(activation.configured)
      assert_includes(errors.string, 'automatic turn retry state')
      assert_equal(legacy_retry_marker_payload, File.binread(record))
    end
  end

  def test_retry_record_absence_and_temporary_files_do_not_require_capabilities
    with_transition_host do |host, _paths|
      candidate = host.candidate
      host.send(:require_compatible_turn_retries!, candidate)
      root = File.join(host.instance_variable_get(:@state), 'turn-retries')
      nested = File.join(root, 'workspace', 'session')
      FileUtils.mkdir_p(File.join(nested, 'empty'))
      host.send(:require_compatible_turn_retries!, candidate)
      files = %w[thread.json.lock thread.json.tmp .thread.tmp].map { |name| File.join(nested, name) }
      files.each { |path| File.binwrite(path, 'retained temporary state') }
      host.send(:require_compatible_turn_retries!, candidate)
      files.each { |path| assert_equal('retained temporary state', File.binread(path)) }
    end
  end

  def test_retry_record_inventory_errors_refuse_preparation_and_activation
    with_transition_host do |host, paths|
      candidate = host.candidate
      contract_path = File.join(candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path)).merge('turnRetryStateSchema' => 1, 'turnRetryManagedTurnProof' => 1, 'turnRetryEvidenceSQLite' => 1)
      File.write(contract_path, JSON.generate(contract))
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])
      root = File.join(host.instance_variable_get(:@state), 'turn-retries')
      nested = File.join(root, 'workspace', 'session')
      record = File.join(nested, 'thread.json')
      FileUtils.mkdir_p(nested)
      payload = JSON.generate('schema' => 2, 'private' => 'retained bytes')
      File.binwrite(record, payload)
      original_children = Dir.method(:children)
      [root, nested].product([Errno::EACCES, Errno::EIO]).each do |unreadable, failure|
        Dir.define_singleton_method(:children) do |directory|
          raise failure, directory if directory == unreadable

          original_children.call(directory)
        end
        begin
          error = assert_raises(DevWorkspaceHost::Error) { host.send(:prepare_profile, ['--source', paths.fetch(:source)]) }
          assert_includes(error.message, 'cannot inspect automatic turn retry state')
          error = assert_raises(DevWorkspaceHost::Error) { host.send(:activate_candidate, candidate, prepared:) }
          assert_includes(error.message, 'cannot inspect automatic turn retry state')
          errors = StringIO.new
          environment = host.instance_variable_get(:@env).merge('DEV_WORKSPACE_ACTIVATION' => '1')
          refute(File.exist?(host.instance_variable_get(:@profile)))
          environment = install_source_profile(environment, package: candidate)
          activation = ActivationGuardHost.new(package: candidate, env: environment, out: StringIO.new, err: errors)
          profile = activation.send(:profile_link_token)
          with_inherited_activation_transition(activation) do
            assert_equal(1, activation.run('workspace-host', ['_activate']))
          end
          refute(activation.configured)
          assert_includes(errors.string, 'cannot inspect automatic turn retry state')
          assert_equal(profile, activation.send(:profile_link_token))
          File.unlink(environment.fetch('DEV_WORKSPACES_PROFILE'))
          refute_includes(host.events, [:sessions_quiesced])
          refute_includes(host.events, [:configured])
          assert_equal(payload, File.binread(record))
        ensure
          Dir.define_singleton_method(:children, original_children)
        end
      end
    end
  end

  def test_retry_record_non_directory_root_refuses_without_changing_bytes
    with_transition_host do |host, _paths|
      root = File.join(host.instance_variable_get(:@state), 'turn-retries')
      FileUtils.mkdir_p(File.dirname(root))
      File.binwrite(root, 'not a directory')
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_turn_retries!, host.candidate) }
      assert_includes(error.message, 'cannot inspect automatic turn retry state')
      assert_equal('not a directory', File.binread(root))
    end
  end

  def test_archive_recovery_and_tracking_receipts_require_capable_packages
    with_transition_host do |host, paths|
      package = make_package(paths.fetch(:root), 'archive-contract')
      path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(path))
      %w[archiveRecoveryPolicy trackingSyncPolicy archiveExecutionPolicy].each { |key| contract.delete(key) }
      File.write(path, JSON.generate(contract))
      host.send(:require_compatible_archive_recovery!, package)
      state = host.instance_variable_get(:@state)
      {
        ['archived-worktrees', 'workspace', 'session', 'operation', 'inventory.json'] => { 'schema' => 2 },
        ['tracking-sync', 'workspace', 'session.json'] => {},
        ['portal', 'workspace', 'lifecycle-operations.json'] => { 'schema' => 2 }
      }.each do |parts, value|
        record = File.join(state, *parts)
        FileUtils.mkdir_p(File.dirname(record))
        File.write(record, JSON.generate(value))
        assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_archive_recovery!, package) }
        File.unlink(record)
      end
      contract.merge!('archiveRecoveryPolicy' => 2, 'trackingSyncPolicy' => 1, 'archiveExecutionPolicy' => 1)
      File.write(path, JSON.generate(contract))
      record = File.join(state, 'tracking-sync', 'workspace', 'session.json')
      File.write(record, '{}')
      host.send(:require_compatible_archive_recovery!, package)
    end
  end

  def test_committed_archive_inventory_requires_policy_three
    with_transition_host do |host, paths|
      package = make_package(paths.fetch(:root), 'committed-archive-contract')
      path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(path))
      state = host.instance_variable_get(:@state)
      record = File.join(state, 'archived-worktrees', 'workspace', 'session', 'operation', 'inventory.json')
      FileUtils.mkdir_p(File.dirname(record))
      File.write(record, JSON.generate('schema' => 3))
      contract['archiveRecoveryPolicy'] = 2
      File.write(path, JSON.generate(contract))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_archive_recovery!, package) }
      contract['archiveRecoveryPolicy'] = 3
      File.write(path, JSON.generate(contract))
      host.send(:require_compatible_archive_recovery!, package)
      File.write(record, JSON.generate('schema' => 2))
      host.send(:require_compatible_archive_recovery!, package)
      partial = File.join(File.dirname(record), 'checkout', 'record.json')
      FileUtils.mkdir_p(File.dirname(partial))
      File.write(partial, JSON.generate('format' => 3))
      contract['archiveRecoveryPolicy'] = 2
      File.write(path, JSON.generate(contract))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_archive_recovery!, package) }
      File.unlink(record)
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_archive_recovery!, package) }
    end
  end

  def test_sensitive_sessions_require_a_capable_candidate
    with_transition_host do |host, paths|
      old = make_package(paths.fetch(:root), 'without-sensitive-support')
      host.send(:require_compatible_sensitive_sessions!, old)
      record = File.join(host.instance_variable_get(:@state), 'sensitive-sessions', 'workspace', 'session.json')
      FileUtils.mkdir_p(File.dirname(record), mode: 0o700)
      File.write(record, '{}')
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_sensitive_sessions!, old) }
      contract = File.join(old, 'share/workspace-portal/runtime-contract.json')
      data = JSON.parse(File.read(contract))
      data['sensitiveSessionsPolicy'] = 1
      File.write(contract, JSON.generate(data))
      host.send(:require_compatible_sensitive_sessions!, old)
    end
  end

  def test_recovery_state_blocks_a_predecessor_that_ignores_holds_and_receipts
    with_transition_host do |host, paths|
      state = host.instance_variable_get(:@state)
      predecessor = make_package(paths.fetch(:root), 'predecessor', recovery_policy: nil)
      compatible = make_package(paths.fetch(:root), 'compatible')
      host.send(:require_compatible_session_recovery!, predecessor)
      %w[session-recovery submissions].each do |kind|
        directory = File.join(state, kind, 'scope')
        FileUtils.mkdir_p(directory)
        record = File.join(directory, 'example.json')
        File.write(record, '{}')
        error = assert_raises(DevWorkspaceHost::Error) do
          host.send(:require_compatible_session_recovery!, predecessor)
        end
        assert_includes(error.message, 'execution holds and durable submission receipts')
        host.send(:require_compatible_session_recovery!, compatible)
        File.unlink(record)
      end
    end
  end

  def test_switch_keeps_current_codex_without_numeric_history_and_restarts_as_one_pair
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))

      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))

      assert_equal(1, host.send(:profile_generation))
      refute_path_exists(File.join(host.instance_variable_get(:@state), 'codex/generations'))
      assert_equal(File.realpath(paths.fetch(:system_codex)), File.realpath(host.send(:active_codex)))
      assert_includes(host.events, [:configured])
      assert_includes(host.events, [:consumers_restarted])
    end
  end

  def test_candidate_switch_uses_the_exact_source_and_accepts_a_ready_expanded_team
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      previous = File.realpath(host.instance_variable_get(:@profile))
      host.candidate = make_package(paths.fetch(:root), 'package-two')
      host.executing_package = host.candidate
      host.registration_argv = [] # This case exercises the idle predecessor dispatcher.

      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      locks = File.join(workspace, 'worktrees', '.locks')
      FileUtils.mkdir_p(locks)
      journal = File.join(locks, '2026-09-07-ready.creation.json')
      preset = {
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
      File.write(journal, JSON.generate(
        'schema' => 3, 'slug' => '2026-09-07-ready', 'goal_sha256' => 'c' * 64,
        'run_codex' => true, 'state' => 'ready', 'model' => 'gpt-6-sol',
        'effort' => 'high', 'direct_team' => preset
      ))
      File.chmod(0o600, journal)
      manifest_directory = File.join(workspace, 'work', '2026-09-07-ready')
      FileUtils.mkdir_p(manifest_directory)
      socket = host.send(:instance_runtime, host.send(:registry).entries.fetch(0)).fetch(:codex)
      File.write(File.join(manifest_directory, 'portal.yml'), YAML.dump(
        'codex' => { 'thread_id' => 'thread-one', 'socket_path' => socket },
        'creation' => { 'state' => 'ready' }
      ))
      host.delegate_quiesce = true

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(previous, File.realpath(host.instance_variable_get(:@profile)))
      host.quiesce_output = "quiesced terminal: 2026-09-07-ready\n"
      host.fail_set_before_profile = true
      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source), '--from-candidate']))
      assert_equal(previous, File.realpath(host.instance_variable_get(:@profile)))
      assert_includes(host.events, [:sessions_restored, previous])
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source), '--from-candidate']))
      invocation = host.events.find { |event| event.first == :quiesce_invocation }.fetch(1)
      assert_equal(File.join(previous, 'libexec/workspace-portal/dev-session'), invocation.fetch(0))
      assert_equal(previous, invocation.fetch(invocation.index('--expected-host-generation') + 1))
      assert_includes(invocation, '--package-transition')
      assert_equal(File.realpath(host.candidate), File.realpath(host.instance_variable_get(:@profile)))
      assert_equal(2, host.send(:profile_generation))
    end
  end

  def test_candidate_repair_selected_pending_uses_the_exact_successor_reader
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:system_codex), paths.fetch(:current_root))
      native = File.realpath(host.send(:active_codex))
      host.fail_activation = true
      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      selected = File.realpath(host.instance_variable_get(:@profile))
      token = host.send(:profile_link_token)
      pending_path = host.send(:pending_codex_file)
      pending = File.binread(pending_path)
      assert_equal(1, JSON.parse(pending).fetch('schema'))
      assert_equal(selected, JSON.parse(pending).fetch('package_root'))
      assert_equal(native, File.realpath(host.send(:active_codex)))

      selected_called = File.join(paths.fetch(:root), 'selected-reader-called')
      File.write(File.join(selected, 'bin/workspace-portal'), "#!/bin/sh\ntouch #{selected_called.shellescape}\nexit 1\n")
      host.candidate = make_package(paths.fetch(:root), 'corrected-package')
      host.executing_package = host.candidate
      helper = File.join(host.candidate, 'bin/workspace-portal')
      captured = File.join(paths.fetch(:root), 'candidate-reader-argv')
      # Inject only the reader outcome here. The Go/Ruby scanner fixture owns
      # canonical-record validation and ancillary-file classification.
      write_reader = lambda do |success|
        outcome = success ? "printf '%s\\n' '{\"schema\":1,\"required\":false,\"sessions\":[]}'\n" : "exit 1\n"
        File.write(helper, <<~SH + outcome)
          #!/bin/sh
          if [ "$1 $2" = "snajpagent-runtime retained-inventory" ]; then
            printf '%s\\n' '{"version":1,"disposition":"absent","phases":[]}'
            exit 0
          fi
          [ "$1" = pi-team-preflight ] || exit 1
          printf '%s\\n' "$0" "$@" > #{captured.shellescape}
        SH
      end
      host.define_singleton_method(:run_pi_team_preflight) do |roots, target = nil|
        DevWorkspaceHost::Host.instance_method(:run_pi_team_preflight).bind_call(self, roots, target)
      end
      arguments = ['switch', '--source', paths.fetch(:source), '--from-candidate']
      expected = [helper, 'pi-team-preflight', '--state-root', host.instance_variable_get(:@state),
        '--workspace', host.send(:registry).entries.first.fetch('root'),
        '--source-package', selected, '--target-package', host.candidate]
      host.events.clear
      write_reader.call(false)
      assert_equal(1, host.run('workspace-host', arguments.dup))
      assert_includes(host.instance_variable_get(:@err).string, 'Pi team preflight reader failed')
      assert_equal(expected, File.readlines(captured, chomp: true))
      assert_equal(selected, File.realpath(host.instance_variable_get(:@profile)))
      assert_equal(token, host.send(:profile_link_token))
      assert_equal(pending, File.binread(pending_path))
      assert_equal(native, File.realpath(host.send(:active_codex)))
      refute(host.events.any? { |event| %i[profile_set configured sessions_quiesced].include?(event.first) })
      refute(File.exist?(selected_called))

      host.define_singleton_method(:write_pending_codex_update) do |package, codex, plans, no_codex_restart: false|
        super(package, codex, plans, no_codex_restart:)
        events << [:pending_target, pending_codex_update]
      end
      write_reader.call(true)
      assert_equal(0, host.run('workspace-host', arguments.dup))
      expected_after_selection = expected.dup
      expected_after_selection[expected.index('--source-package') + 1] = host.candidate
      assert_equal(expected_after_selection, File.readlines(captured, chomp: true))
      assert_equal(File.realpath(host.candidate), File.realpath(host.instance_variable_get(:@profile)))
      assert_equal(2, host.send(:profile_generation))
      successor = host.events.find { |event| event.first == :pending_target }.fetch(1)
      assert_equal(File.realpath(host.candidate), successor.fetch('package_root'))
      assert_equal(native, successor.fetch('codex_path'))
      assert_nil(host.send(:pending_codex_update))
      refute(File.exist?(pending_path))
      assert_equal(native, File.realpath(host.send(:active_codex)))
      assert_includes(host.events, [:configured])
      refute(host.events.any? { |event| %i[profile_rolled_back profile_selected].include?(event.first) })
      refute_includes(host.events, [:sessions_restored, selected])
      refute(File.exist?(selected_called))
    end
  end

  def test_candidate_switch_rejects_a_different_source_package
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      previous = File.realpath(host.instance_variable_get(:@profile))
      host.executing_package = make_package(paths.fetch(:root), 'unmatched-package')
      host.candidate = make_package(paths.fetch(:root), 'package-two')

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source), '--from-candidate']))
      assert_equal(previous, File.realpath(host.instance_variable_get(:@profile)))
      assert_includes(host.instance_variable_get(:@err).string, 'exact unselected source package')
    end
  end

  def test_candidate_switch_requires_an_installed_profile
    with_transition_host do |host, paths|
      host.executing_package = host.candidate

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source), '--from-candidate']))
      refute(File.exist?(host.instance_variable_get(:@profile)))
      assert_includes(host.instance_variable_get(:@err).string, 'selected workspace package')
    end
  end

  def test_candidate_switch_still_refuses_an_unfinished_creation
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      previous = File.realpath(host.instance_variable_get(:@profile))
      host.candidate = make_package(paths.fetch(:root), 'package-two')
      host.executing_package = host.candidate
      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      locks = File.join(workspace, 'worktrees', '.locks')
      FileUtils.mkdir_p(locks)
      journal = File.join(locks, '2026-09-07-pending.creation.json')
      File.write(journal, JSON.generate(
        'schema' => 1, 'slug' => '2026-09-07-pending',
        'goal_sha256' => 'b' * 64, 'run_codex' => true,
        'state' => 'creating', 'tmux_identity' => 'a' * 64
      ))
      File.chmod(0o600, journal)

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source), '--from-candidate']))
      assert_equal(previous, File.realpath(host.instance_variable_get(:@profile)))
      assert_includes(host.instance_variable_get(:@err).string, '(creation)')
    end
  end

  def test_switch_rejects_a_nonactivating_profile_change
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))

      assert_equal(
        1,
        host.run('workspace-host', ['switch', '--source', paths.fetch(:source), '--no-start'])
      )
      refute(File.exist?(host.instance_variable_get(:@profile)))
    end
  end

  def test_public_rollback_refuses_the_selected_forward_generation
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))

      assert_equal(1, host.run('workspace-host', ['rollback']))
      assert_equal(1, host.send(:profile_generation))
      assert_includes(host.instance_variable_get(:@err).string, 'forward-only')
    end
  end

  def test_switch_refuses_unfinished_session_lifecycle_operations
    DevWorkspaceHost::LIFECYCLE_JOURNALS.each do |journal|
      kind = journal.fetch('name')
      with_transition_host do |host, paths|
        host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
        workspace = host.send(:registry).entries.fetch(0).fetch('root')
        locks = File.join(workspace, 'worktrees', '.locks')
        FileUtils.mkdir_p(locks)
        File.write(File.join(locks, "2026-09-07-pending.#{kind}.json"), "{}\n")

        assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
        refute(File.exist?(host.instance_variable_get(:@profile)))
      end
    end
  end

  def test_switch_refuses_an_unfinished_session_creation
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      locks = File.join(workspace, 'worktrees', '.locks')
      FileUtils.mkdir_p(locks)
      journal = File.join(locks, '2026-09-07-pending.creation.json')
      File.write(
        journal,
        JSON.generate(
          'schema' => 1,
          'slug' => '2026-09-07-pending',
          'goal_sha256' => 'b' * 64,
          'run_codex' => true,
          'state' => 'creating',
          'tmux_identity' => 'a' * 64
        ) + "\n"
      )
      File.chmod(0o600, journal)

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      refute(File.exist?(host.instance_variable_get(:@profile)))
      assert_includes(host.instance_variable_get(:@err).string, '(creation)')
    end
  end

  def test_switch_refuses_an_unfinished_managed_session_creation
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      locks = File.join(workspace, 'worktrees', '.locks')
      FileUtils.mkdir_p(locks)
      journal = File.join(locks, '2026-09-07-managed.creation.json')
      binding_digest = 'c' * 64
      File.write(
        journal,
        JSON.generate(
          'schema' => 2,
          'slug' => '2026-09-07-managed',
          'goal_sha256' => 'b' * 64,
          'run_codex' => true,
          'state' => 'creating',
          'tmux_identity' => 'a' * 64,
          'model' => 'gpt-6-astra',
          'effort' => 'xhigh',
          'agent_team_binding' => "v1.fixture.#{binding_digest}",
          'agent_team_binding_digest' => binding_digest
        ) + "\n"
      )
      File.chmod(0o600, journal)

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      refute(File.exist?(host.instance_variable_get(:@profile)))
      assert_includes(host.instance_variable_get(:@err).string, '(creation)')
    end
  end

  def test_switch_allows_a_completed_session_creation_journal
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      locks = File.join(workspace, 'worktrees', '.locks')
      FileUtils.mkdir_p(locks)
      journal = File.join(locks, '2026-09-07-ready.creation.json')
      File.write(
        journal,
        JSON.generate(
          'schema' => 1,
          'slug' => '2026-09-07-ready',
          'goal_sha256' => 'b' * 64,
          'run_codex' => true,
          'state' => 'ready'
        ) + "\n"
      )
      File.chmod(0o600, journal)

      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(1, host.send(:profile_generation))
    end
  end

  def test_switch_fails_closed_on_a_creating_journal_without_a_tmux_identity
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      locks = File.join(workspace, 'worktrees', '.locks')
      FileUtils.mkdir_p(locks)
      journal = File.join(locks, '2026-09-07-legacy.creation.json')
      File.write(
        journal,
        JSON.generate(
          'schema' => 1,
          'slug' => '2026-09-07-legacy',
          'goal_sha256' => 'b' * 64,
          'run_codex' => true,
          'state' => 'creating'
        ) + "\n"
      )
      File.chmod(0o600, journal)

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      refute(File.exist?(host.instance_variable_get(:@profile)))
      assert_includes(host.instance_variable_get(:@err).string, 'creation journal has an invalid shape')
    end
  end

  def test_switch_refuses_an_unfinished_session_fork
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      locks = File.join(workspace, 'worktrees', '.locks')
      FileUtils.mkdir_p(locks)
      File.write(File.join(locks, '2026-09-07-fork.fork.json'), "{}\n")

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      refute(File.exist?(host.instance_variable_get(:@profile)))
      assert_includes(host.instance_variable_get(:@err).string, '(fork)')
    end
  end

  def test_switch_refuses_an_unfinished_session_start
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      locks = File.join(workspace, 'worktrees', '.locks')
      FileUtils.mkdir_p(locks)
      File.write(File.join(locks, '2026-09-07-restart.start.json'), "{}\n")

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      refute(File.exist?(host.instance_variable_get(:@profile)))
      assert_includes(host.instance_variable_get(:@err).string, '(start)')
    end
  end

  def test_switch_fails_closed_on_a_malformed_creation_journal
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      locks = File.join(workspace, 'worktrees', '.locks')
      FileUtils.mkdir_p(locks)
      journal = File.join(locks, '2026-09-07-broken.creation.json')
      File.write(journal, "{\n")
      File.chmod(0o600, journal)

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      refute(File.exist?(host.instance_variable_get(:@profile)))
      assert_includes(
        host.instance_variable_get(:@err).string,
        'session backend compatibility: cannot read backend evidence'
      )
    end
  end

  def test_switch_refuses_a_reserved_agent_team_migration_journal
    with_transition_host do |host, paths|
      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      locks = File.join(workspace, 'worktrees', '.locks')
      FileUtils.mkdir_p(locks)
      File.write(
        File.join(locks, '2026-09-22-pending.agent-teams-migration.json'),
        "reserved for the forward migration\n"
      )

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_includes(host.instance_variable_get(:@err).string, '(agent-teams migration)')
      refute(File.exist?(host.instance_variable_get(:@profile)))
    end
  end

  def test_package_transition_drains_portals_before_proof_and_restores_only_running_on_refusal
    with_transition_host(busy: ['active native turn']) do |host, paths|
      unit = 'workspace-portal@example-workspace.service'
      host.define_singleton_method(:portal_service_state) do |name|
        stopped = events.include?([:command, 'systemctl', '--user', 'stop', name])
        {'ActiveState' => stopped ? 'inactive' : 'active', 'MainPID' => stopped ? '0' : '17', 'ControlPID' => '0'}
      end
      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      stop = host.events.index([:command, 'systemctl', '--user', 'stop', unit])
      restore = host.events.index([:command, 'systemctl', '--user', 'start', unit])
      refute_nil(stop)
      refute_nil(restore)
      assert_operator(stop, :<, restore)
      refute(host.events.any? { |event| event.first == :profile_set })
      assert_includes(host.instance_variable_get(:@err).string, 'active native turn')
    end
  end

  def test_partial_portal_drain_restores_prior_running_services_and_keeps_stopped_services_stopped
    with_transition_host do |host, paths|
      registry = host.send(:registry)
      root = make_workspace(paths.fetch(:root), 'second')
      registry.register(name: 'second', root:, hostname: 'second.workspace.example.test', aliases: [], replace: false)
      host.define_singleton_method(:portal_service_state) do |unit|
        stopped = events.include?([:command, 'systemctl', '--user', 'stop', unit])
        if unit.include?('@second')
          raise DevWorkspaceHost::Error, 'unsettled second portal'
        end
        {'ActiveState' => stopped ? 'inactive' : 'active', 'MainPID' => stopped ? '0' : '17', 'ControlPID' => '0'}
      end
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:drain_portal_services) }
      assert_includes(error.message, 'unsettled second portal')
      assert_includes(host.events, [:command, 'systemctl', '--user', 'start', 'workspace-portal@example-workspace.service'])
      refute_includes(host.events, [:command, 'systemctl', '--user', 'start', 'workspace-portal@second.service'])
    end
    with_transition_host(busy: ['active native turn']) do |host, paths|
      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      refute(host.events.any? { |event| event[0, 4] == [:command, 'systemctl', '--user', 'start'] })
    end
  end

  def test_package_transition_refuses_an_undrained_process_and_reports_failed_compensation
    with_transition_host do |host, paths|
      host.define_singleton_method(:portal_service_state) do |_|
        {'ActiveState' => 'active', 'MainPID' => '17', 'ControlPID' => '0'}
      end
      original = host.method(:system!)
      host.define_singleton_method(:system!) do |*argv|
        raise DevWorkspaceHost::Error, 'restore failed' if argv[0, 3] == ['systemctl', '--user', 'start']
        original.call(*argv)
      end
      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      message = host.instance_variable_get(:@err).string
      assert_includes(message, 'did not drain')
      assert_includes(message, 'restore failed')
      refute_includes(host.events, [:sessions_quiesced])
      refute(host.events.any? { |event| event.first == :profile_set })
    end
  end

  def test_deferred_portal_start_survives_native_marker_publication_during_configuration
    with_transition_host do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      host.registration_digest = 'b' * 64
      host.registration_argv = ['-c', 'agents.dw_updated.config_file=/nix/store/updated-role.toml']
      host.define_singleton_method(:configure_user_services) do |defer_portals:|
        events << [:configured_deferred, defer_portals]
        registration_plans.each do |entry, plan|
          write_registration_marker(entry, File.realpath(@system_codex), plan)
        end
      end
      with_inherited_activation_transition(host) do
        host.send(:write_pending_codex_update, host.candidate, File.realpath(host.send(:active_codex)), host.send(:registration_plans))
        host.send(:activate, [])
      end
      assert_includes(host.events, [:configured_deferred, true])
      assert_includes(host.events, [:command, 'systemctl', '--user', 'start', 'workspace-portal@example-workspace.service'])
    end
  end

  def test_deferred_service_configuration_keeps_portals_stopped_until_native_restart
    with_transition_host do |host, _|
      DevWorkspaceHost::Host.instance_method(:configure_user_services).bind_call(host, defer_portals: true)
      commands = host.events.filter_map { |event| event.drop(1) if event.first == :command }
      portal = 'workspace-portal@example-workspace.service'
      assert_includes(commands, ['systemctl', '--user', 'enable', portal])
      scope = 'workspace-saved-scope@example-workspace.service'
      assert_includes(commands, ['systemctl', '--user', 'enable', scope])
      assert_includes(commands, ['systemctl', '--user', 'restart', scope])
      refute(commands.any? { |command| command.include?(portal) && (command.include?('--now') || command.include?('try-restart') || command.include?('start')) })
    end
  end

  def test_provider_service_configuration_restarts_only_registered_state_without_starting_units
    [false, true].each do |defer_portals|
      with_transition_host do |host, paths|
        entry = host.send(:registry).entries.first
        second = make_workspace(paths.fetch(:root), 'second')
        host.send(:registry).register(name: 'second', root: second, hostname: 'second.workspace.example.test', aliases: [], replace: false)
        state_path = host.send(:provider_state_path, entry)
        FileUtils.mkdir_p(File.dirname(state_path), mode: 0700)
        original = JSON.generate('operation' => {'id' => 'aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa', 'phase' => 'waiting', 'target' => 'daybreak',
          'catalogDigest' => 'b' * 64, 'snapshot' => {'package_root' => host.candidate}},
          'receipts' => {'aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa' => {'target' => 'daybreak', 'catalogDigest' => 'b' * 64}})
        File.write(state_path, original, mode: 'w', perm: 0600)
        foreign = entry.merge('name' => 'unregistered')
        foreign_path = host.send(:provider_state_path, foreign)
        FileUtils.mkdir_p(File.dirname(foreign_path), mode: 0700)
        File.write(foreign_path, original)

        host.send(:with_transition_lock) do
          DevWorkspaceHost::Host.instance_method(:configure_user_services).bind_call(host, defer_portals:)
        end
        commands = host.events.filter_map { |event| event.drop(1) if event.first == :command }
        worker = host.send(:provider_worker_unit, entry)
        provider_commands = commands.select { |command| command.any? { |arg| arg.start_with?('workspace-codex-provider@') } }
        assert_equal([['systemctl', '--user', 'try-restart', worker]], provider_commands)
        assert_operator(commands.index(['systemctl', '--user', 'daemon-reload']), :<, commands.index(provider_commands.first))
        assert_equal(original, File.binread(state_path))
        assert_equal(original, File.binread(foreign_path))
        if defer_portals
          portal = 'workspace-portal@example-workspace.service'
          refute(commands.any? { |command| command.include?(portal) && (command.include?('--now') || command.include?('try-restart') || command.include?('start')) })
        end
      end
    end
  end

  def test_provider_service_restart_error_retains_selected_forward_generation
    with_transition_host do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      entry = host.send(:registry).entries.first
      selected = host.candidate
      host.candidate = make_package(paths.fetch(:root), 'worker-target')
      [selected, host.candidate].each do |package|
        path = File.join(package, 'share/workspace-portal/runtime-contract.json')
        File.write(path, JSON.generate(JSON.parse(File.read(path)).merge('codexProviderStateSchema' => 1, 'codexProviderTransitionPolicy' => 1)))
      end
      host.define_singleton_method(:provider_catalog) do
        {'digest' => 'b' * 64, 'catalog' => {'schema' => 1, 'initialProvider' => 'openai', 'providers' => [
          {'id' => 'openai', 'label' => 'Fixture source', 'kind' => 'subscription'},
          {'id' => 'daybreak', 'label' => 'Fixture target', 'kind' => 'subscription'}
        ]}}
      end
      identity = 'aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa'
      host.send(:legacy_provider_command, ['request', entry.fetch('name'), 'daybreak', identity])
      assert_equal(identity, host.send(:provider_state, entry).dig('operation', 'id'))
      state_path = host.send(:provider_state_path, entry)
      original = File.binread(state_path)
      configure = DevWorkspaceHost::Host.instance_method(:configure_user_services)
      host.define_singleton_method(:configure_user_services) { |**options| configure.bind_call(self, **options) }
      command = host.method(:system!)
      worker = host.send(:provider_worker_unit, entry)
      host.define_singleton_method(:system!) do |*argv|
        raise DevWorkspaceHost::Error, 'provider try-restart failed' if argv == ['systemctl', '--user', 'try-restart', worker]
        command.call(*argv)
      end

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_includes(host.instance_variable_get(:@err).string, 'provider try-restart failed')
      assert_equal(host.candidate, File.realpath(host.instance_variable_get(:@profile)))
      assert_equal(host.candidate, host.send(:pending_codex_update).fetch('package_root'))
      assert_equal(original, File.binread(state_path))
    end
  end

  def test_provider_service_replacement_joins_admitted_generation_and_blocks_new_effects
    with_transition_host do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      entry = host.send(:registry).entries.first
      path = host.send(:provider_state_path, entry)
      FileUtils.mkdir_p(File.dirname(path), mode: 0700)
      original = JSON.generate('operation' => {'id' => 'aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa', 'target' => 'daybreak', 'phase' => 'waiting',
        'snapshot' => {'package_root' => host.candidate}, 'catalogDigest' => 'b' * 64})
      File.write(path, original, mode: 'w', perm: 0600)
      worker = host.send(:provider_worker_unit, entry)
      admitted, release, attempting = Queue.new, Queue.new, Queue.new
      effects = 0
      blocked = nil
      command = host.method(:system!)
      host.define_singleton_method(:system!) do |*argv|
        if argv == ['systemctl', '--user', 'try-restart', worker]
          begin
            with_current_generation_lock(mode: File::LOCK_SH | File::LOCK_NB) { effects += 1 }
          rescue DevWorkspaceHost::Error => error
            blocked = error.message
          end
        end
        command.call(*argv)
      end
      helper = Thread.new do
        host.send(:with_current_generation_lock, mode: File::LOCK_SH) { admitted << true; release.pop }
      end
      Timeout.timeout(3) { admitted.pop }
      activation = Thread.new do
        attempting << true
        host.send(:with_transition_lock) do
          DevWorkspaceHost::Host.instance_method(:configure_user_services).bind_call(host, defer_portals: true)
        end
      end
      Timeout.timeout(3) { attempting.pop }
      refute(activation.join(0.05), 'service replacement did not join the admitted generation reader')
      release << true
      Timeout.timeout(3) { helper.value; activation.value }
      assert_equal('workspace package transition is in progress; retry shortly', blocked)
      assert_equal(0, effects)
      assert_equal(original, File.binread(path))
      host.send(:with_current_generation_lock, mode: File::LOCK_SH | File::LOCK_NB) { effects += 1 }
      assert_equal(1, effects)
    ensure
      release << true if helper&.alive?
      helper&.join(3)
      activation&.join(3)
    end
  end

  def test_switch_quiesces_before_changing_the_profile_generation
    with_transition_host do |host, paths|
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))

      probe = host.events.index { |event| event.first == :registration_probed }
      quiesce = host.events.index([:sessions_quiesced])
      profile_set = host.events.index { |event| event.first == :profile_set }
      refute_nil(probe)
      refute_nil(quiesce)
      refute_nil(profile_set)
      assert_operator(probe, :<, quiesce)
      assert_operator(quiesce, :<, profile_set)
      stop = host.events.index([:command, 'systemctl', '--user', 'stop', 'workspace-portal@example-workspace.service'])
      refute_nil(stop)
      assert_operator(stop, :<, quiesce)
      refute(host.events.any? { |event| event[0, 4] == [:command, 'systemctl', '--user', 'start'] })
    end
  end

  def test_switch_refuses_incompatible_cluster_helpers_while_cluster_state_exists
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      FileUtils.mkdir_p(
        File.join(
          workspace, '.dev-clusters', 'beta', 'clusters',
          '2026-09-07-active-cluster'
        )
      )
      incompatible = make_package(paths.fetch(:root), 'package-incompatible', cluster_contract: false)
      host.candidate = incompatible

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      refute(File.exist?(host.instance_variable_get(:@profile)))
      assert_includes(
        host.instance_variable_get(:@err).string,
        'target package has no compatible cluster-state contract'
      )
    end
  end

  def test_switch_accepts_a_stricter_cluster_transition_policy
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      cluster = File.join(
        workspace, '.dev-clusters', 'beta', 'clusters',
        '2026-09-07-active-cluster'
      )
      FileUtils.mkdir_p(cluster)
      File.write(File.join(cluster, 'socket-dir'), "/tmp/workspace-scoped-socket\n")
      host.candidate = make_package(
        paths.fetch(:root),
        'package-stricter-policy',
        transition_policy: DevWorkspaceHost::RUNTIME_CONTRACT.fetch(
          'developmentClusterTransitionPolicy'
        ) + 1
      )

      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(1, host.send(:profile_generation))
    end
  end

  def test_policy_two_predecessor_adopts_a_schema_one_policy_three_package
    with_cluster_transition_policy(2) do
      with_transition_host do |host, paths|
        host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
        cluster = recorded_cluster!(host)
        host.candidate = make_package(paths.fetch(:root), 'package-policy-three', transition_policy: 3)
        probe_cluster_adoption!(host.candidate)

        assert_equal(1, DevWorkspaceHost::RUNTIME_CONTRACT.fetch('developmentClusterStateSchema'))
        assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
        assert_equal(1, host.send(:profile_generation))
        assert(File.file?(File.join(cluster, 'adoption-called')))
      end
    end
  end

  def test_policy_three_refuses_policy_two_before_adoption_or_profile_changes
    [false, true].each do |held|
      with_transition_host do |host, paths|
        host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
        assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
        previous = File.realpath(host.instance_variable_get(:@profile))
        cluster = recorded_cluster!(host)
        if held
          File.write(File.join(cluster, 'maintenance-hold.json'), JSON.generate(
            'version' => 1, 'mode' => 'maintenance', 'phase' => 'held'
          ))
        end
        original_files = Dir.children(cluster).to_h { |name| [name, File.binread(File.join(cluster, name))] }
        host.candidate = make_package(paths.fetch(:root), 'package-old-policy', transition_policy: 2)
        probe_cluster_adoption!(host.candidate)
        host.events.clear

        assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
        assert_equal(previous, File.realpath(host.instance_variable_get(:@profile)))
        assert_equal(1, host.send(:profile_generation))
        refute(host.events.any? { |event| %i[sessions_quiesced profile_set consumers_restarted].include?(event.first) })
        refute(File.exist?(File.join(cluster, 'adoption-called')))
        assert_equal(original_files, Dir.children(cluster).to_h { |name| [name, File.binread(File.join(cluster, name))] })
        assert_includes(host.instance_variable_get(:@err).string, 'no compatible cluster-state contract')
        assert_includes(host.instance_variable_get(:@err).string, 'preserve retained cluster state and select a reviewed compatible package')
        refute_includes(host.instance_variable_get(:@err).string, 'reset these clusters first')
      end
    end
  end

  def test_policy_three_still_defers_equal_and_newer_candidates_to_provider_adoption
    [3, 4].each do |policy|
      with_transition_host do |host, paths|
        host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
        cluster = recorded_cluster!(host)
        host.candidate = make_package(paths.fetch(:root), 'package-refused-adoption', transition_policy: policy)
        probe_cluster_adoption!(host.candidate, exit_status: 1)

        assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
        assert(File.file?(File.join(cluster, 'adoption-called')))
        refute(File.exist?(host.instance_variable_get(:@profile)))
        refute_includes(host.events, [:sessions_quiesced])
      end
    end
  end

  def test_candidate_activation_refuses_policy_two_before_provider_adoption
    with_transition_host do |host, paths|
      cluster = recorded_cluster!(host)
      package = make_package(paths.fetch(:root), 'package-old-activation', transition_policy: 2)
      probe_cluster_adoption!(package)
      environment = host.instance_variable_get(:@env).merge('DEV_WORKSPACE_ACTIVATION' => '1')
      error_output = StringIO.new
      environment = install_source_profile(environment, package:)
      activation = ActivationGuardHost.new(package:, env: environment, out: StringIO.new, err: error_output)

      with_inherited_activation_transition(activation) do
        assert_equal(1, activation.run('workspace-host', ['_activate']))
      end
      refute(activation.configured)
      refute(File.exist?(File.join(cluster, 'adoption-called')))
      assert_includes(error_output.string, 'no compatible cluster-state contract')
    end
  end

  def test_policy_three_does_not_restrict_old_policy_when_no_cluster_state_exists
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      host.candidate = make_package(paths.fetch(:root), 'package-no-clusters', transition_policy: 2)

      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(1, host.send(:profile_generation))
    end
  end

  def test_policy_three_keeps_schema_metadata_and_malformed_contract_refusals
    [
      '{',
      { 'developmentClusterStateSchema' => 2 },
      { 'trackingMaxBytes' => 1 },
      { 'developmentClusterTransitionPolicy' => '3' }
    ].each do |invalid|
      with_transition_host do |host, paths|
        host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
        cluster = recorded_cluster!(host)
        package = make_package(paths.fetch(:root), 'package-invalid-contract', transition_policy: 3)
        contract = File.join(package, 'share/workspace-portal/runtime-contract.json')
        value = invalid.is_a?(Hash) ? JSON.generate(JSON.parse(File.binread(contract)).merge(invalid)) : invalid
        File.write(contract, value)
        probe_cluster_adoption!(package)
        host.candidate = package

        assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
        refute(File.exist?(host.instance_variable_get(:@profile)))
        refute(File.exist?(File.join(cluster, 'adoption-called')))
        refute_includes(host.events, [:sessions_quiesced])
      end
    end
  end

  def test_switch_refuses_unadoptable_precontract_cluster_state
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      FileUtils.mkdir_p(
        File.join(
          workspace, '.dev-clusters', 'alpha', 'clusters',
          '2026-09-07-active-cluster'
        )
      )

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      refute(File.exist?(host.instance_variable_get(:@profile)))
      assert_includes(
        host.instance_variable_get(:@err).string,
        'pre-contract cluster cannot be adopted'
      )
    end
  end

  def test_switch_refuses_the_password_cluster_without_recorded_socket_identity
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      FileUtils.mkdir_p(
        File.join(
          workspace, '.dev-clusters', 'alpha', 'clusters',
          '2026-08-18-alpha-password-reset'
        )
      )

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      refute(File.exist?(host.instance_variable_get(:@profile)))
      assert_includes(
        host.instance_variable_get(:@err).string,
        'pre-contract cluster cannot be adopted'
      )
    end
  end

  def test_switch_uses_the_installed_predecessor_contract_not_the_invoking_package
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      host.candidate = make_package(paths.fetch(:root), 'package-precontract', cluster_contract: false)
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))

      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      FileUtils.mkdir_p(
        File.join(
          workspace, '.dev-clusters', 'alpha', 'clusters',
          '2026-09-07-unadoptable'
        )
      )
      host.candidate = make_package(paths.fetch(:root), 'package-contract')

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(1, host.send(:profile_generation))
      assert_includes(
        host.instance_variable_get(:@err).string,
        'pre-contract cluster cannot be adopted'
      )
    end
  end

  def test_switch_validates_cluster_state_owned_by_a_contract_predecessor
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))

      workspace = host.send(:registry).entries.fetch(0).fetch('root')
      cluster = File.join(
        workspace, '.dev-clusters', 'alpha', 'clusters',
        '2026-09-07-contract-state'
      )
      FileUtils.mkdir_p(cluster)
      File.write(File.join(cluster, 'socket-dir'), "/tmp/workspace-scoped-socket\n")
      host.candidate = make_package(paths.fetch(:root), 'package-next-contract')

      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(2, host.send(:profile_generation))
    end
  end

  def test_candidate_activation_rechecks_precontract_cluster_adoption
    Dir.mktmpdir('workspace-host-activation-test') do |directory|
      root = make_workspace(directory, 'workspace')
      config = File.join(directory, 'config', 'registry.json')
      DevWorkspaceHost::Registry.new(config).register(
        name: 'example-workspace', root:, hostname: 'example-workspace.workspace.example.test',
        aliases: [], replace: false
      )
      FileUtils.mkdir_p(
        File.join(
          root, '.dev-clusters', 'beta', 'clusters',
          '2026-09-07-precontract'
        )
      )
      package = make_package(directory, 'candidate')
      error_output = StringIO.new
      environment = host_environment(directory, config:).merge(
        'DEV_WORKSPACE_ACTIVATION' => '1'
      )
      environment = install_source_profile(environment, package:)
      host = ActivationGuardHost.new(
        package:, env: environment, out: StringIO.new, err: error_output
      )

      with_inherited_activation_transition(host) do
        assert_equal(1, host.run('workspace-host', ['_activate']))
      end
      refute(host.configured)
      assert_includes(error_output.string, 'pre-contract cluster cannot be adopted')
    end
  end

  def test_busy_switch_keeps_the_old_codex_and_retries_only_the_pending_update
    with_transition_host(busy: ['example-workspace/active']) do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(File.realpath(paths.fetch(:old_codex)), File.realpath(host.send(:active_codex)))
      assert_equal(File.realpath(host.candidate), host.send(:pending_codex_update).fetch('package_root'))
      refute_includes(host.events, [:consumers_restarted])

      host.busy = []
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(File.realpath(paths.fetch(:system_codex)), File.realpath(host.send(:active_codex)))
      assert_nil(host.send(:pending_codex_update))
      assert_includes(host.events, [:consumers_restarted])
    end
  end

  def test_terminal_restoration_attempts_every_session_with_one_package_generation
    Dir.mktmpdir('workspace-host-restoration-test') do |directory|
      first = {
        'name' => 'first', 'root' => make_workspace(directory, 'first'),
        'hostname' => 'first.workspace.example.test'
      }
      second = {
        'name' => 'second', 'root' => make_workspace(directory, 'second'),
        'hostname' => 'second.workspace.example.test'
      }
      config = File.join(directory, 'config', 'registry.json')
      environment = host_environment(directory, config:)
      state = environment.fetch('DEV_WORKSPACES_STATE')
      target = make_package(directory, 'target-package', empty_pi_state_root: state)
      profile = environment.fetch('DEV_WORKSPACES_PROFILE')
      FileUtils.mkdir_p(File.dirname(profile))
      File.symlink(target, profile)
      host = RestorationHost.new(
        fail_slug: 'broken', env: environment,
        out: StringIO.new, err: StringIO.new
      )
      host.define_singleton_method(:package_root) { target }

      error = assert_raises(DevWorkspaceHost::Error) do
        host.send(
          :restore_quiesced_sessions,
          [[first, 'broken'], [second, 'restored']],
          package: target
        )
      end

      assert_includes(error.message, 'first/broken: injected sync failure')
      assert_equal({
        'argv' => ['pi-team-preflight', '--state-root', state],
        'absent' => %w[codex-teams monitor-operations session-communication progress-observers pi-runtime pi-questions pi-plans portal].map { |name| File.join(state, name) }
      }, JSON.parse(File.read(File.join(target, 'pi-preflight-invocation.json'))))
      assert_equal(2, host.invocations.length)
      host.invocations.each do |_environment, command, arguments|
        assert_equal(File.join(target, 'libexec/workspace-portal/dev-session'), command)
        assert_equal(target, arguments.fetch(arguments.index('--expected-host-generation') + 1))
        assert_equal(
          File.join(target, 'bin/workspace-portal'),
          arguments.fetch(arguments.index('--portal-command') + 1)
        )
        configured = arguments.each_index.filter_map do |index|
          arguments[index + 1] if arguments[index] == '--cluster-provider'
        end
        assert_equal(
          [
            "alpha=#{File.join(target, 'libexec/workspace-portal/alpha-devcluster')}",
            "beta=#{File.join(target, 'libexec/workspace-portal/beta-devcluster')}"
          ],
          configured
        )
        assert_equal(
          DevWorkspaceProfileIdentity.token(profile),
          arguments.fetch(arguments.index('--expected-host-profile-token') + 1)
        )
      end
    end
  end

  def test_terminal_restoration_preserves_the_primary_failure
    Dir.mktmpdir('workspace-host-restoration-error-test') do |directory|
      entry = {
        'name' => 'first', 'root' => make_workspace(directory, 'first'),
        'hostname' => 'first.workspace.example.test'
      }
      config = File.join(directory, 'config', 'registry.json')
      environment = host_environment(directory, config:)
      state = environment.fetch('DEV_WORKSPACES_STATE')
      target = make_package(directory, 'target-package', empty_pi_state_root: state)
      host = RestorationHost.new(
        fail_slug: 'broken', env: environment,
        out: StringIO.new, err: StringIO.new
      )
      host.define_singleton_method(:package_root) { target }
      primary = DevWorkspaceHost::Error.new('injected primary failure')

      error = assert_raises(DevWorkspaceHost::Error) do
        host.send(
          :reraise_after_terminal_restoration,
          primary,
          [[entry, 'broken']],
          package: target
        )
      end

      assert_equal(
        'injected primary failure; unable to restore terminal clients: ' \
        'first/broken: injected sync failure',
        error.message
      )
      assert_equal({
        'argv' => ['pi-team-preflight', '--state-root', state],
        'absent' => %w[codex-teams monitor-operations session-communication progress-observers pi-runtime pi-questions pi-plans portal].map { |name| File.join(state, name) }
      }, JSON.parse(File.read(File.join(target, 'pi-preflight-invocation.json'))))
    end
  end

  def test_failed_switch_keeps_the_selected_forward_generation_and_pending_evidence
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      first_codex = File.realpath(host.send(:active_codex))

      host.candidate = make_package(paths.fetch(:root), 'package-two')
      host.fail_activation = true
      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))

      assert_equal(2, host.send(:profile_generation))
      assert_equal(first_codex, File.realpath(host.send(:active_codex)))
      refute_includes(host.events, [:profile_selected, 1])
      refute_nil(host.send(:pending_codex_update))
    end
  end

  def test_failed_link_install_keeps_the_selected_forward_generation_and_pending_evidence
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      first_codex = File.realpath(host.send(:active_codex))

      host.candidate = make_package(paths.fetch(:root), 'package-two')
      host.fail_links = true
      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))

      assert_equal(2, host.send(:profile_generation))
      assert_equal(first_codex, File.realpath(host.send(:active_codex)))
      refute_includes(host.events, [:profile_selected, 1])
      refute_nil(host.send(:pending_codex_update))
    end
  end

  def test_forward_retry_preserves_pending_evidence_when_the_candidate_was_already_selected
    with_transition_host do |host, paths|
      host.fail_activation = true
      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      assert_equal(1, host.send(:profile_generation))
      first_pending = host.send(:pending_codex_update)
      refute_nil(first_pending)
      restored = host.events.count { |event| event.first == :sessions_restored }

      host.fail_links = true
      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))

      assert_equal(1, host.send(:profile_generation))
      assert_equal(first_pending.fetch('package_root'), host.send(:pending_codex_update).fetch('package_root'))
      assert_equal(restored, host.events.count { |event| event.first == :sessions_restored })
    end
  end

  def test_post_commit_profile_selection_failure_preserves_the_forward_candidate_and_pending_evidence
    with_transition_host do |host, paths|
      host.fail_set_after_profile = true

      assert_equal(1, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))

      assert_equal(1, host.send(:profile_generation))
      assert_equal(File.realpath(host.candidate), File.realpath(host.instance_variable_get(:@profile)))
      refute_nil(host.send(:pending_codex_update))
      refute(host.events.any? { |event| event.first == :sessions_restored })
    end
  end

  def test_failed_codex_adoption_keeps_the_forward_target_and_pending_evidence
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      previous = File.realpath(host.send(:active_codex))
      replacement = make_codex(paths.fetch(:root), 'codex-replacement')
      host.instance_variable_set(:@system_codex, replacement)
      host.fail_restart = true
      restarts_before = host.events.count { |event| event == [:consumers_restarted] }

      assert_equal(1, host.run('workspace-host', ['reconcile-codex']))

      assert_equal(File.realpath(replacement), File.realpath(host.send(:active_codex)))
      refute_equal(previous, File.realpath(host.send(:active_codex)))
      refute_nil(host.send(:pending_codex_update))
      assert_equal(restarts_before + 1, host.events.count { |event| event == [:consumers_restarted] })
    end
  end

  private

  def retry_policy_record(host, create: true)
    workspace = host.send(:registry).entries.fetch(0).fetch('root')
    path = File.join(host.instance_variable_get(:@state), 'turn-retry-policy', Digest::SHA256.hexdigest(workspace), '2026-10-24-policy.json')
    FileUtils.mkdir_p(File.dirname(path), mode: 0o700) if create
    path
  end

  def set_retry_policy_capability(package, value)
    path = File.join(package, 'share/workspace-portal/runtime-contract.json')
    contract = JSON.parse(File.read(path))
    value.nil? ? contract.delete('turnRetrySessionPolicy') : contract['turnRetrySessionPolicy'] = value
    File.write(path, JSON.generate(contract))
  end

  def recorded_cluster!(host)
    workspace = host.send(:registry).entries.fetch(0).fetch('root')
    cluster = File.join(workspace, '.dev-clusters', 'beta', 'clusters', '2026-09-07-contract-state')
    FileUtils.mkdir_p(cluster)
    File.write(File.join(cluster, 'socket-dir'), "/tmp/workspace-scoped-socket\n")
    cluster
  end

  def probe_cluster_adoption!(package, exit_status: 0)
    helper = File.join(package, 'libexec/workspace-portal/beta-devcluster')
    File.write(helper, <<~SH)
      #!/bin/sh
      [ "$1" = transition-adopt ] || exit 1
      printf 'adoption attempted\\n' > "$DEVCLUSTER_WORKSPACE/.dev-clusters/beta/clusters/$2/adoption-called"
      exit #{exit_status}
    SH
  end

  # Model the predecessor's declared policy with the unchanged host algorithm.
  def with_cluster_transition_policy(policy)
    original = DevWorkspaceHost::RUNTIME_CONTRACT
    DevWorkspaceHost.send(:remove_const, :RUNTIME_CONTRACT)
    DevWorkspaceHost.const_set(:RUNTIME_CONTRACT, original.merge('developmentClusterTransitionPolicy' => policy).freeze)
    yield
  ensure
    DevWorkspaceHost.send(:remove_const, :RUNTIME_CONTRACT)
    DevWorkspaceHost.const_set(:RUNTIME_CONTRACT, original)
  end

end

class WorkspaceHostTest
  def test_portal_delivery_fence_precedes_preparation_and_activation_effects
    with_transition_host do |host, paths|
      host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
      prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])
      workspace = host.send(:registry).entries.first.fetch('root')
      records = pi_creation_records(workspace)
      saved = write_pi_creation_records(host.instance_variable_get(:@state), workspace, records, receipt: false)
      claim = {'source' => {'kind' => 'portal_delivery', 'id' => 'd' * 64},
        'session' => {'workspace' => workspace, 'slug' => records[:binding].fetch('slug'),
          'incarnation' => records[:binding].fetch('session_incarnation')},
        'lead' => {'incarnation' => records[:binding].fetch('conversations').first.fetch('incarnation'),
          'nativeId' => records[:binding].fetch('conversations').first.fetch('native_id')}, 'members' => []}
      host.team_preflight_output = JSON.generate('schema' => 3, 'required' => true, 'sessions' => [claim], 'piPreparations' => [],
        'piRuntimes' => [{'session' => claim.fetch('session'), 'generation' => records[:journal].fetch('native_generation'), 'phase' => 'starting'}])
      target = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(target)).merge(session_backend_target_contract).merge('piTeamRecords' => WorkspaceSessionBackends::TEAM_FIELDS)
      contract.delete('piPortalDelivery')
      File.write(target, JSON.generate(contract))
      before = saved.to_h { |key, path| [key, File.binread(path)] }
      [-> { host.send(:prepare_profile, ['--source', paths.fetch(:source)]) },
       -> { host.send(:activate_candidate, host.candidate, prepared:) }].each do |operation|
        error = assert_raises(DevWorkspaceHost::Error, &operation)
        assert_match(/portal.*delivery/i, error.message)
      end
      refute(host.events.any? { |event| %i[profile_set sessions_quiesced configured consumers_restarted].include?(event.first) })
      contract['piPortalDelivery'] = 1
      File.write(target, JSON.generate(contract))
      host.send(:require_compatible_session_backends!, host.candidate)
      saved.each { |key, path| assert_equal(before.fetch(key), File.binread(path)) }
    end
  end

  def test_native_input_delivery_reserved_runtime_fences_old_target_without_members
    with_transition_host do |host, _paths|
      workspace = host.send(:registry).entries.first.fetch('root')
      state = host.instance_variable_get(:@state)
      records = pi_creation_records(workspace)
      saved = write_pi_creation_records(state, workspace, records, receipt: false)
      host.team_preflight_output = JSON.generate(
        'schema' => 3, 'required' => false, 'sessions' => [], 'piPreparations' => [],
        'piRuntimes' => [{'session' => {'workspace' => workspace, 'slug' => records[:binding].fetch('slug'),
          'incarnation' => records[:binding].fetch('session_incarnation')},
          'generation' => records[:journal].fetch('native_generation'), 'phase' => 'starting', 'inputDelivery' => true}])
      path = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(path)).merge(session_backend_target_contract).merge('piInputDelivery' => 1)
      File.write(path, JSON.generate(contract.reject { |key, _| key == 'piInputDelivery' }))
      before = saved.to_h { |key, file| [key, File.binread(file)] }
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate) }
      assert_match(/input delivery/, error.message)
      File.write(path, JSON.generate(contract))
      host.send(:require_compatible_session_backends!, host.candidate)
      saved.each { |key, file| assert_equal(before.fetch(key), File.binread(file)) }
      refute(host.events.any? { |event| %i[profile_set configured sessions_quiesced consumers_restarted].include?(event.first) })
    end
  end
end
