# frozen_string_literal: true

require_relative '../support/workspace_host_test_case'
require_relative 'agent_team_registration_test'
require_relative 'live_switch_test'

class WorkspaceHostTest < Minitest::Test
  def test_goal_tool_marker_adds_only_its_tool_and_requires_native_launch_cutover
    Dir.mktmpdir do |directory|
      package, entry, host = registration_host(directory)
      path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(path)).merge('workspaceReportingPolicy' => 4)
      contract.delete('codexAutomaticGoals')
      contract.delete('sessionTasks')
      File.write(path, JSON.generate(contract))
      invocation = host.send(:reporting_server_invocation, entry, package:)
      encode = lambda do |tools|
        values = [['command', invocation.first], ['args', invocation.drop(1)], ['required', true], ['enabled_tools', tools]]
        values.concat(tools.map { |tool| ["tools.#{tool}.approval_mode", 'approve'] })
        values.flat_map { |key, value| ['-c', "mcp_servers.team_reporting.#{key}=#{JSON.generate(value)}"] }
      end
      tasks = encode.call(%w[report_to_lead session_communication monitor_operation maintain_goal session_tasks])
      [1, nil, true, 1.0, 0, '1'].each do |marker|
        File.write(path, JSON.generate(contract.merge('codexAutomaticGoals' => 1, 'sessionTasks' => marker)))
        assert_equal marker.eql?(1), host.send(:valid_reporting_registration_argv?, tasks, entry, package)
      end
      File.write(path, JSON.generate(contract))
      old_argv = encode.call(%w[report_to_lead session_communication monitor_operation])
      assert host.send(:valid_reporting_registration_argv?, old_argv, entry, package)
      host.responses = {entry.fetch('name') => registration_response(argv: old_argv)}
      old = host.send(:registration_plan_for, entry, package:)
      codex = File.realpath(host.send(:active_codex))
      host.send(:write_registration_marker, entry, codex, old)

      File.write(path, JSON.generate(contract.merge('codexAutomaticGoals' => 1)))
      argv = encode.call(%w[report_to_lead session_communication monitor_operation maintain_goal])
      assert host.send(:valid_reporting_registration_argv?, argv, entry, package)
      refute host.send(:valid_reporting_registration_argv?, old_argv, entry, package)
      refute host.send(:valid_reporting_registration_argv?, argv.map { |v| v.sub('tools.maintain_goal.approval_mode="approve"', 'tools.maintain_goal.approval_mode="deny"') }, entry, package)
      host.responses = {entry.fetch('name') => registration_response(argv:)}
      current = host.send(:registration_plan_for, entry, package:)
      assert host.send(:registration_restart_required?, [[entry, current]], codex)
      [nil, true, 1.0, 2, '1'].each do |bad|
        File.write(path, JSON.generate(contract.merge('codexAutomaticGoals' => bad)))
        refute host.send(:valid_reporting_registration_argv?, argv, entry, package)
      end
    end
  end

  def test_goal_tool_package_change_checks_actual_launch_before_preserving_busy_native
    with_reporting_transition_host(reporting_policy: 4) do |host, paths|
      source = host.candidate
      target = File.join(paths.fetch(:root), 'package-two')
      [source, target].each do |package|
        path = File.join(package, 'share/workspace-portal/runtime-contract.json')
        contract = JSON.parse(File.read(path)).merge('codexAutomaticGoals' => 1,
          'maintenanceStateSchema' => 2, 'maintenancePolicy' => 2, 'maintenanceHeldCompletionPolicy' => 1)
        File.write(path, JSON.generate(contract))
      end
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]))
      entry = host.send(:registry).entries.first
      codex = File.realpath(host.send(:active_codex))
      marker_path = host.send(:registration_marker_path, entry)
      original = File.binread(marker_path)
      marker = host.send(:load_registration_marker, entry)
      same = host.send(:registration_plan_for, entry, package: source)
      assert(host.send(:valid_reporting_registration_argv?, same.argv, entry, source))
      assert(host.send(:marker_has_semantics?, marker, codex, same))
      refute(host.send(:registration_restart_required?, [[entry, same]], codex))
      refute(host.send(:codex_restart_required?, [[entry, same]], codex, package: source, predecessor: source))
      prepared = {'candidatePackage' => source, 'candidateCodex' => codex, 'maintenanceTarget' => true}
      refute(host.send(:maintenance_switch_required?, prepared))

      changed = host.send(:registration_plan_for, entry, package: target)
      assert(host.send(:valid_reporting_registration_argv?, changed.argv, entry, target))
      refute_equal(same.argv, changed.argv)
      assert_equal(host.send(:normalized_reporting_argv, same.argv), host.send(:normalized_reporting_argv, changed.argv))
      assert_equal(codex, File.realpath(host.send(:codex_for_package, target)))
      [source, target].each do |package|
        path = File.join(package, 'share/workspace-portal/runtime-contract.json')
        current = File.binread(path)
        [4, nil, 5.0, 6].each do |policy|
          File.write(path, JSON.generate(JSON.parse(current).merge('livePackageSwitchPolicy' => policy)))
          refute(host.send(:marker_has_semantics?, marker, codex, changed))
          assert(host.send(:registration_restart_required?, [[entry, changed]], codex))
          assert(host.send(:maintenance_switch_required?, prepared.merge('candidatePackage' => target)))
        end
        File.write(path, current)
      end
      assert(host.send(:marker_has_semantics?, marker, codex, changed))
      refute(host.send(:registration_restart_required?, [[entry, changed]], codex))
      refute(host.send(:maintenance_switch_required?, prepared.merge('candidatePackage' => target)))

      [host.instance_variable_get(:@state), host.instance_variable_get(:@profile), entry.fetch('root'),
       'maintain_goal', 'approve', 'required=true'].each do |value|
        invalid = same.dup
        invalid.argv = same.argv.map { |arg| arg.gsub(value, "#{value}-changed") }
        refute(host.send(:valid_reporting_registration_argv?, invalid.argv, entry, source), value)
        refute(host.send(:marker_has_semantics?, marker, codex, invalid), value)
        assert(host.send(:registration_restart_required?, [[entry, invalid]], codex), value)
      end
      host.candidate = target
      host.busy = ['active lead and member']
      host.events.clear
      assert_equal(0, host.run('workspace-host', ['switch', '--source', paths.fetch(:source)]), host.instance_variable_get(:@err).string)
      assert_equal(target, File.realpath(host.instance_variable_get(:@profile)))
      assert_equal(codex, File.realpath(host.send(:active_codex)))
      refute(host.events.any? { |event| %i[sessions_quiesced consumers_restarted].include?(event.first) || event.last.to_s.start_with?('workspace-maintenance@') })
      assert_nil(host.send(:pending_codex_update))
      assert_equal(original, File.binread(marker_path), 'live switch rewrote the actual launch marker')
    end
  end
end
