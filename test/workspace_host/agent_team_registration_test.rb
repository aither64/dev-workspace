# frozen_string_literal: true

require_relative '../support/workspace_host_test_case'

class WorkspaceHostTest < Minitest::Test
  def test_monitor_startup_validates_each_retained_policy_and_requires_tool_cutover
    Dir.mktmpdir do |directory|
      package, entry, host = registration_host(directory)
      contract_path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path))
      invocation = host.send(:reporting_server_invocation, entry, package:)
      encode = lambda do |tools|
        values = [['command', invocation.first], ['args', invocation.drop(1)], ['required', true], ['enabled_tools', tools]]
        values.concat(tools.map { |tool| ["tools.#{tool}.approval_mode", 'approve'] })
        values.flat_map { |key, value| ['-c', "mcp_servers.team_reporting.#{key}=#{JSON.generate(value)}"] }
      end
      plans = {}
      [1, 2, 3, 4].each do |policy|
        tools = %w[report_to_lead session_communication monitor_operation].first([policy, 3].min)
        File.write(contract_path, JSON.generate(contract.merge('workspaceReportingPolicy' => policy)))
        argv = encode.call(tools)
        assert host.send(:reporting_startup_contract?, package)
        assert host.send(:valid_reporting_registration_argv?, argv, entry, package)
        refute host.send(:valid_reporting_registration_argv?, argv + ['-c', 'agents.unowned=1'], entry, package)
        refute host.send(:valid_reporting_registration_argv?, argv.map { |v| v.sub('="approve"', '="deny"') }, entry, package)
        host.responses = {entry.fetch('name') => registration_response(argv:)}
        plans[policy] = host.send(:registration_plan_for, entry, package:)
      end
      codex = File.realpath(host.send(:active_codex))
      # An existing policy-2 helper cannot advertise the new monitor tool merely
      # because the selected package is capable: the launch set must cut over.
      predecessor = make_package(directory, 'predecessor')
      File.write(File.join(predecessor, 'share/workspace-portal/runtime-contract.json'),
        JSON.generate(contract.merge('workspaceReportingPolicy' => 2)))
      old = plans.fetch(2).dup
      old.package_root = predecessor
      old.argv = old.argv.map { |v| v.sub(package, predecessor) }
      host.send(:write_registration_marker, entry, codex, old)
      assert host.send(:registration_restart_required?, [[entry, plans.fetch(3)]], codex)
      # Policies 3 and 4 have identical tool argv; the helper decoder still
      # requires the ordinary idle cutover at this semantic boundary.
      File.write(File.join(predecessor, 'share/workspace-portal/runtime-contract.json'),
        JSON.generate(contract.merge('workspaceReportingPolicy' => 3)))
      old = plans.fetch(3).dup
      old.package_root = predecessor
      old.argv = old.argv.map { |v| v.sub(package, predecessor) }
      assert(host.send(:valid_reporting_registration_argv?, old.argv, entry, predecessor))
      host.send(:write_registration_marker, entry, codex, old)
      assert_equal(old.package_root, host.send(:load_registration_marker, entry).dig('launch', 'package_root'))
      assert(host.send(:registration_restart_required?, [[entry, plans.fetch(4)]], codex))
      host.send(:write_registration_marker, entry, codex, plans.fetch(4))
      refute host.send(:registration_restart_required?, [[entry, plans.fetch(4)]], codex)
      refute host.send(:valid_reporting_registration_argv?, encode.call(%w[report_to_lead session_communication]), entry, package)
    end
  end

  def test_monitor_state_requires_compatible_package_even_when_malformed
    Dir.mktmpdir do |directory|
      package, _entry, host = registration_host(directory)
      contract_path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path))
      host.send(:require_compatible_monitor_operations!, package)
      state = File.join(host.instance_variable_get(:@state), 'monitor-operations')
      FileUtils.mkdir_p(state, mode: 0o700)
      File.write(File.join(state, 'malformed.json'), 'not JSON')
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_monitor_operations!, package) }
      assert_includes error.message, 'monitor operation'
      capable = contract.merge('workspaceReportingPolicy' => 3, 'monitorOperationStateSchema' => 1, 'monitorOperationPolicy' => 1)
      File.write(contract_path, JSON.generate(capable))
      host.send(:require_compatible_monitor_operations!, package)
      File.write(contract_path, JSON.generate(capable.merge('workspaceReportingPolicy' => 4)))
      host.send(:require_compatible_monitor_operations!, package)
      %w[monitorOperationPolicy monitorOperationStateSchema].each do |field|
        File.write(contract_path, JSON.generate(capable.merge(field => 2)))
        assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_monitor_operations!, package) }
      end
      File.write(contract_path, '{broken')
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_monitor_operations!, package) }
    end
  end

  def test_observer_state_requires_both_capabilities_without_rewriting_native_contract
    Dir.mktmpdir do |directory|
      package, _entry, host = registration_host(directory)
      path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(path)).merge('workspaceReportingPolicy' => 3,
        'monitorOperationStateSchema' => 1, 'monitorOperationPolicy' => 1)
      File.write(path, JSON.generate(contract))
      host.send(:require_compatible_monitor_operations!, package)
      observers = File.join(host.instance_variable_get(:@state), 'monitor-operations', 'workspace-scope', 'observers')
      FileUtils.mkdir_p(observers, mode: 0o700)
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_monitor_operations!, package) }
      record = File.join(observers, 'malformed.json')
      File.write(record, 'not JSON', mode: 'w', perm: 0600)
      capable = contract.merge('monitorObserverStateSchema' => 1, 'monitorObserverLifecyclePolicy' => 1)
      File.write(path, JSON.generate(capable))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_monitor_operations!, package) }
      File.write(record, JSON.generate('schema' => 1, 'owner' => {}))
      host.send(:require_compatible_monitor_operations!, package)
      %w[monitorObserverStateSchema monitorObserverLifecyclePolicy].each do |field|
        [nil, 2, '1', true].each do |value|
          File.write(path, JSON.generate(capable.merge(field => value)))
          assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_monitor_operations!, package) }
        end
      end
      File.write(path, JSON.generate(capable))
      FileUtils.rm_rf(observers)
      File.write(observers, 'unreadable observer directory shape')
      host.send(:require_compatible_monitor_operations!, package)
      File.write(path, JSON.generate(contract))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_monitor_operations!, package) }
    end
  end

  def test_session_communication_requires_capable_package_and_startup_tools
    Dir.mktmpdir do |directory|
      package, entry, host = registration_host(directory)
      state = File.join(host.instance_variable_get(:@state), 'session-communication', 'fixture')
      FileUtils.mkdir_p(state, mode: 0o700)
      File.write(File.join(state, 'state.json'), '{}')
      contract_path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path))
      File.write(contract_path, JSON.generate(contract.merge('workspaceReportingPolicy' => 1).reject { |k, _| k == 'sessionCommunicationPolicy' }))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_communication!, package) }
      File.write(contract_path, JSON.generate(contract.merge('workspaceReportingPolicy' => 2, 'sessionCommunicationPolicy' => 1)))
      host.send(:require_compatible_session_communication!, package)
      invocation = host.send(:reporting_server_invocation, entry, package:)
      values = [['command', invocation.first], ['args', invocation.drop(1)], ['required', true],
                ['enabled_tools', %w[report_to_lead session_communication]],
                ['tools.report_to_lead.approval_mode', 'approve'], ['tools.session_communication.approval_mode', 'approve']]
      argv = values.flat_map { |key, value| ['-c', "mcp_servers.team_reporting.#{key}=#{JSON.generate(value)}"] }
      assert host.send(:valid_reporting_registration_argv?, argv, entry, package)
      refute host.send(:valid_reporting_registration_argv?, argv.take(10), entry, package)
    end
  end

  def test_communication_tool_change_requires_restart_but_package_path_does_not
    Dir.mktmpdir do |directory|
      package, entry, host = registration_host(directory, argv: [])
      contract_path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path))
      invocation = host.send(:reporting_server_invocation, entry, package:)
      values = [['command', invocation.first], ['args', invocation.drop(1)], ['required', true],
                ['enabled_tools', ['report_to_lead']], ['tools.report_to_lead.approval_mode', 'approve']]
      encode = ->(items) { items.flat_map { |key, value| ['-c', "mcp_servers.team_reporting.#{key}=#{JSON.generate(value)}"] } }
      File.write(contract_path, JSON.generate(contract.merge('workspaceReportingPolicy' => 1)))
      host.responses = { entry.fetch('name') => registration_response(argv: encode.call(values)) }
      old_plan = host.send(:registration_plan_for, entry, package:)
      codex = File.realpath(host.send(:active_codex))
      host.send(:write_registration_marker, entry, codex, old_plan)
      candidate = make_package(directory, 'candidate')
      File.write(File.join(candidate, 'share/workspace-portal/runtime-contract.json'), JSON.generate(contract.merge('workspaceReportingPolicy' => 2)))
      values[0][1] = host.send(:reporting_server_invocation, entry, package: candidate).first
      values[3][1] = %w[report_to_lead session_communication]
      values << ['tools.session_communication.approval_mode', 'approve']
      host.responses = { entry.fetch('name') => registration_response(argv: encode.call(values)) }
      plan = host.send(:registration_plan_for, entry, package: candidate)
      assert host.send(:registration_restart_required?, [[entry, plan]], codex)
      host.send(:write_registration_marker, entry, codex, plan)
      equivalent = make_package(directory, 'equivalent')
      File.write(File.join(equivalent, 'share/workspace-portal/runtime-contract.json'), JSON.generate(contract.merge('workspaceReportingPolicy' => 2)))
      values[0][1] = host.send(:reporting_server_invocation, entry, package: equivalent).first
      host.responses = { entry.fetch('name') => registration_response(argv: encode.call(values)) }
      equivalent_plan = host.send(:registration_plan_for, entry, package: equivalent)
      refute host.send(:registration_restart_required?, [[entry, equivalent_plan]], codex)
    end
  end

  def test_fork_provider_receipts_require_capable_packages_before_journaling_and_after_completion
    Dir.mktmpdir do |directory|
      package, entry, host = registration_host(directory)
      workspace = entry.fetch('root')
      slug = '2026-10-18-provider-fork'
      receipt = legacy_portal_creation_receipt(workspace, slug, 'c' * 64)
      request = receipt.fetch('request')
      request.delete('goal')
      request.merge!('kind' => 'fork', 'provider' => 'openai', 'source' => '2026-10-18-source',
        'sourceThreadId' => 'source-thread', 'sourceIdentity' => 'a' * 64)
      creations = File.join(host.instance_variable_get(:@state), 'portal',
        "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}", 'creations')
      FileUtils.mkdir_p(creations, mode: 0o700)
      path = File.join(creations, "#{slug}.json")
      contract_path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path)).merge('codexProviderScopedStateSchema' => 2,
        'codexProviderScopedTransitionPolicy' => 1, 'codexProviderForkCreationPolicy' => 1)
      %w[running ready].each do |state|
        receipt['state'] = state
        File.write(path, JSON.generate(receipt))
        File.chmod(0o600, path)
        refute File.exist?(host.send(:provider_state_path, entry))
        File.write(contract_path, JSON.generate(contract.reject { |key, _| key == 'codexProviderForkCreationPolicy' }))
        error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_provider_state!, package) }
        assert_includes error.message, 'fork provider receipts'
        File.write(contract_path, JSON.generate(contract))
        host.send(:require_compatible_provider_state!, package)
      end
    end
  end

  def test_native_creation_receipts_require_the_paired_forward_inventory
    Dir.mktmpdir do |directory|
      _package, entry, host = registration_host(directory)
      workspace = entry.fetch('root')
      slug = '2026-12-13-native-receipt'
      creations = host.send(:private_portal_creation_directory, entry)
      unless creations
        key = "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}"
        creations = File.join(host.instance_variable_get(:@state), 'portal', key, 'creations')
        FileUtils.mkdir_p(creations, mode: 0o700)
      end
      path = File.join(creations, "#{slug}.json")
      { 6 => 'new', 7 => 'fork', 8 => 'plan' }.each do |schema, kind|
        request = { 'backend' => 'snajpagent', 'kind' => kind, 'slug' => slug }
        receipt = { 'schema' => schema, 'workspace' => workspace, 'request' => request, 'snajpagent' => {} }
        File.write(path, JSON.generate(receipt))
        File.chmod(0o600, path)
        assert_empty host.send(:unfinished_portal_managed_creations, entry, snajpagent_recovery: true)
        assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }
        request['kind'] = 'ordinary'
        File.write(path, JSON.generate(receipt))
        assert_raises(DevWorkspaceHost::Error) do
          host.send(:unfinished_portal_managed_creations, entry, snajpagent_recovery: true)
        end
      end
    end
  end

  def test_provider_plan_receipts_survive_managed_and_direct_host_inspection
    Dir.mktmpdir do |directory|
      _package, entry, host = registration_host(directory)
      workspace = entry.fetch('root')
      slug = '2026-10-18-provider-plan'
      receipt = managed_portal_creation_receipt(workspace, slug, 'c' * 64, state: 'ready')
      request = receipt.fetch('request')
      request.delete('goal')
      request.merge!('kind' => 'plan', 'provider' => 'openai', 'destinationSettings' => true,
        'source' => '2026-10-18-source', 'sourceThreadId' => 'source-thread',
        'sourceIdentity' => 'a' * 64, 'planTurnId' => 'plan-turn', 'planSha256' => 'b' * 64)
      creations = File.join(host.instance_variable_get(:@state), 'portal',
        "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}", 'creations')
      FileUtils.mkdir_p(creations, mode: 0o700)
      path = File.join(creations, "#{slug}.json")
      write = lambda do
        File.write(path, JSON.generate(receipt))
        File.chmod(0o600, path)
      end
      [2, 3].each do |schema|
        if schema == 3
          receipt.delete('agentTeamBinding')
          receipt.delete('agentTeamBindingDigest')
          receipt['schema'] = 3
          receipt['directTeam'] = {'id' => request.fetch('team'), 'name' => 'Solo', 'description' => 'Direct threads',
            'catalogDigest' => request.fetch('catalogDigest'), 'teamDigest' => 'b' * 64,
            'leadModel' => receipt.fetch('model'), 'leadEffort' => receipt.fetch('effort'), 'roles' => ['lead'], 'members' => []}
        end
        receipt['state'] = 'ready'
        write.call
        assert_empty host.send(:unfinished_portal_managed_creations, entry)
        receipt['state'] = 'paused'
        write.call
        assert_equal ["#{entry.fetch('name')}/#{slug} (portal #{schema == 2 ? 'managed' : 'direct'} creation)"],
          host.send(:unfinished_portal_managed_creations, entry)
      end
      request['destinationSettings'] = false
      write.call
      assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }
      request['destinationSettings'] = true
      [nil, '../foreign'].each do |value|
        request['provider'] = value
        write.call
        assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }
      end
      request['provider'] = 'openai'
      new_request = request.slice('slug', 'team', 'catalogDigest', 'provider', 'destinationSettings').merge('kind' => 'new', 'goal' => 'New request')
      assert_equal false, host.send(:valid_portal_managed_creation_request?, new_request, slug)
      new_request.delete('destinationSettings')
      assert host.send(:valid_portal_managed_creation_request?, new_request, slug)
    end
  end

  def test_creation_receipts_require_scoped_package_support_before_provider_state_exists
    Dir.mktmpdir do |directory|
      package, entry, host = registration_host(directory)
      workspace = entry.fetch('root')
      slug = '2026-10-18-inherited-plan'
      receipt = legacy_portal_creation_receipt(workspace, slug, 'c' * 64)
      request = receipt.fetch('request')
      request.delete('goal')
      request.merge!('kind' => 'plan', 'destinationSettings' => true,
        'source' => '2026-10-18-source', 'sourceThreadId' => 'source-thread',
        'sourceIdentity' => 'a' * 64, 'planTurnId' => 'plan-turn', 'planSha256' => 'b' * 64)
      creations = File.join(host.instance_variable_get(:@state), 'portal',
        "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}", 'creations')
      FileUtils.mkdir_p(creations, mode: 0o700)
      path = File.join(creations, "#{slug}.json")
      File.write(path, JSON.generate(receipt))
      File.chmod(0o600, path)
      refute File.exist?(host.send(:provider_state_path, entry))
      contract_path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      original = JSON.parse(File.read(contract_path))
      predecessor = original.reject { |key, _| %w[codexProviderScopedStateSchema codexProviderScopedTransitionPolicy].include?(key) }
      File.write(contract_path, JSON.generate(predecessor))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_provider_state!, package) }
      File.write(contract_path, JSON.generate(original.merge('codexProviderScopedStateSchema' => 2, 'codexProviderScopedTransitionPolicy' => 1)))
      host.send(:require_compatible_provider_state!, package)
      request.delete('destinationSettings')
      request['provider'] = 'openai'
      File.write(path, JSON.generate(receipt))
      File.write(contract_path, JSON.generate(predecessor))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_provider_state!, package) }
      request.delete('provider')
      File.write(path, JSON.generate(receipt))
      File.chmod(0o644, path) # The legacy schema-1 scan retains its original policy.
      host.send(:require_compatible_provider_state!, package)
    end
  end

  def test_provider_preparation_requires_scoped_package_support_before_creation
    Dir.mktmpdir do |directory|
      package, entry, host = registration_host(directory)
      workspace = entry.fetch('root')
      root = File.join(host.instance_variable_get(:@state), 'portal',
        "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}")
      preparations = File.join(root, 'session-preparations')
      FileUtils.mkdir_p(preparations, mode: 0o700)
      id = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
      input = {'rawPrompt' => 'Create scoped work', 'date' => '2026-10-18', 'customName' => '', 'uploadScope' => '', 'attachments' => []}
      %w[team catalog model effort].each { |name| input[name] = {'present' => false, 'value' => ''} }
      input['provider'] = 'openai'
      snapshot = {'input' => input, 'goal' => 'Create scoped work'}
      record = {'schema' => 1, 'workspace' => workspace, 'requestId' => id, 'inputVersion' => 1,
        'receiptId' => 'b' * 64, 'attempt' => 1, 'state' => 'paused', 'phase' => 'naming',
        'startedAt' => '2026-10-18T12:00:00Z', 'updatedAt' => '2026-10-18T12:00:00Z', 'snapshot' => snapshot}
      path = File.join(preparations, "#{id}.json")
      write = lambda do
        record['inputDigest'] = Digest::SHA256.hexdigest(JSON.generate('version' => 1, 'input' => input))
        record['snapshotDigest'] = Digest::SHA256.hexdigest(JSON.generate(snapshot))
        File.write(path, JSON.generate(record))
        File.chmod(0o600, path)
      end
      write.call
      refute File.exist?(host.send(:provider_state_path, entry))
      refute File.exist?(File.join(root, 'creations'))
      contract_path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_provider_state!, package) }
      File.write(contract_path, JSON.generate(contract.merge('codexProviderScopedStateSchema' => 2, 'codexProviderScopedTransitionPolicy' => 1)))
      host.send(:require_compatible_provider_state!, package)
      input.delete('provider')
      write.call
      File.write(contract_path, JSON.generate(contract))
      host.send(:require_compatible_provider_state!, package)
      input['daybreak'] = true
      write.call
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_provider_state!, package) }
      assert_includes(error.message, 'Daybreak')
      File.write(contract_path, JSON.generate(contract.merge('codexDaybreakCreationPolicy' => 1)))
      host.send(:require_compatible_provider_state!, package)
    end
  end

  def test_ready_cli_creation_provider_survives_host_lifecycle_inspection
    with_scoped_provider_host do |host, entry|
      slug = '2026-10-18-cli-provider'
      directory = File.join(entry.fetch('root'), 'worktrees', '.locks')
      FileUtils.mkdir_p(directory, mode: 0o700)
      path = File.join(directory, "#{slug}.creation.json")
      journal = {'schema' => 1, 'slug' => slug, 'goal_sha256' => nil, 'run_codex' => true, 'state' => 'ready', 'provider' => 'openai'}
      write = lambda do
        File.write(path, JSON.generate(journal))
        File.chmod(0o600, path)
      end
      write.call
      assert_equal journal, host.send(:read_private_creation_journal!, path, slug)
      host.send(:require_no_unfinished_lifecycle_operations!, [entry])
      journal.merge!('daybreak' => true, 'goal_sha256' => 'a' * 64)
      write.call
      assert_equal(journal, host.send(:read_private_creation_journal!, path, slug))
      host.send(:require_no_unfinished_lifecycle_operations!, [entry])
      journal['daybreak'] = false
      write.call
      assert_raises(DevWorkspaceHost::Error) { host.send(:read_private_creation_journal!, path, slug) }
      journal.delete('daybreak')
      [nil, '', '../foreign'].each do |value|
        journal['provider'] = value
        write.call
        assert_raises(DevWorkspaceHost::Error) { host.send(:read_private_creation_journal!, path, slug) }
      end
    end
  end

  def test_portal_creation_notification_preference_survives_host_inspection
    Dir.mktmpdir do |directory|
      package, entry, host = registration_host(directory)
      workspace = entry.fetch('root')
      slug = '2026-10-14-notifications'
      receipt = managed_portal_creation_receipt(workspace, slug, 'c' * 64, state: 'ready')
      receipt.delete('agentTeamBinding')
      receipt.delete('agentTeamBindingDigest')
      receipt['schema'] = 3
      receipt['directTeam'] = {
        'id' => receipt.fetch('request').fetch('team'), 'name' => 'Full team', 'description' => 'Direct threads',
        'catalogDigest' => receipt.fetch('request').fetch('catalogDigest'), 'teamDigest' => 'b' * 64,
        'leadModel' => receipt.fetch('model'), 'leadEffort' => receipt.fetch('effort'),
        'roles' => ['lead'], 'members' => []
      }
      assert(host.send(:valid_portal_managed_creation_request?, receipt.fetch('request'), slug))
      creations = File.join(host.instance_variable_get(:@state), 'portal',
                           "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}", 'creations')
      FileUtils.mkdir_p(creations, mode: 0o700)
      File.chmod(0o700, creations)
      path = File.join(creations, "#{slug}.json")
      write = lambda do
        File.write(path, JSON.generate(receipt))
        File.chmod(0o600, path)
      end
      receipt.fetch('request')['daybreak'] = true
      receipt.fetch('request')['automaticGoals'] = false
      write.call
      assert_empty(host.send(:unfinished_portal_managed_creations, entry))
      contract_path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path))
      File.write(contract_path, JSON.generate(contract.reject { |key| key == 'codexDaybreakCreationPolicy' }))
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_provider_state!, package) }
      assert_includes(error.message, 'Daybreak')
      File.write(contract_path, JSON.generate(contract.merge('codexDaybreakCreationPolicy' => 1)))
      host.send(:require_compatible_provider_state!, package)
      receipt.fetch('request').delete('daybreak')
      [true, false].each do |value|
        receipt.fetch('request')['browserNotificationsEnabled'] = value
        write.call
        assert_equal([], host.send(:unfinished_portal_managed_creations, entry))
        receipt['state'] = 'running'
        write.call
        assert_equal(["#{entry.fetch('name')}/#{slug} (portal direct creation)"], host.send(:unfinished_portal_managed_creations, entry))
        receipt['state'] = 'ready'
      end
      [nil, 'false', 0, [], {}].each do |value|
        receipt.fetch('request')['browserNotificationsEnabled'] = value
        write.call
        assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }
      end
    end
  end

  def test_portal_creation_automatic_goals_preserves_receipt_admission
    Dir.mktmpdir do |directory|
      package, entry, host = registration_host(directory)
      workspace = entry.fetch('root')
      slug = '2026-12-11-goal-preference'
      contract_path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      File.write(contract_path, JSON.generate(JSON.parse(File.read(contract_path)).merge(
        'codexProviderScopedStateSchema' => 2, 'codexProviderScopedTransitionPolicy' => 1)))
      creations = File.join(host.instance_variable_get(:@state), 'portal',
        "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}", 'creations')
      FileUtils.mkdir_p(creations, mode: 0o700)
      path = File.join(creations, "#{slug}.json")
      write = lambda do |receipt|
        bytes = JSON.generate(receipt)
        File.write(path, bytes)
        File.chmod(0o600, path)
        bytes
      end

      [2, 3].product(%w[new plan]).each do |schema, kind|
        receipt = managed_portal_creation_receipt(workspace, slug, 'c' * 64, state: 'ready')
        receipt = direct_portal_creation_receipt(receipt) if schema == 3
        request = receipt.fetch('request')
        request.merge!('provider' => 'openai', 'browserNotificationsEnabled' => false)
        if kind == 'plan'
          request.delete('goal')
          request.merge!('kind' => 'plan', 'source' => '2026-12-11-source',
            'sourceThreadId' => 'source-thread', 'sourceIdentity' => 'a' * 64,
            'planTurnId' => 'plan-turn', 'planSha256' => 'b' * 64, 'destinationSettings' => true)
        end
        [:omitted, true, false].each do |value|
          value == :omitted ? request.delete('automaticGoals') : request['automaticGoals'] = value
          %w[ready conflict running paused failed].each do |state|
            receipt['state'] = state
            bytes = write.call(receipt)
            blockers = host.send(:unfinished_portal_managed_creations, entry)
            if %w[ready conflict].include?(state)
              assert_empty blockers
            else
              assert_equal ["#{entry.fetch('name')}/#{slug} (portal #{schema == 2 ? 'managed' : 'direct'} creation)"], blockers
            end
            assert_equal bytes, File.binread(path), 'inspection must preserve the frozen original receipt'
          end
          receipt['state'] = 'ready'
          bytes = write.call(receipt)
          assert_equal({preserved: false}, host.send(:require_profile_transition_sessions!, package))
          assert_equal bytes, File.binread(path)
        end
        [nil, 'true', 'false', 0, 1, 0.0, [], {}].each do |value|
          request['automaticGoals'] = value
          write.call(receipt)
          assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }
        end
        request['automaticGoals'] = true
        [nil, '', '../foreign', true, 1, [], {}].each do |value|
          request['provider'] = value
          write.call(receipt)
          assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }
        end
        request['provider'] = 'openai'
        request['kind'] = 'fork'
        write.call(receipt)
        assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }
      end
      assert_empty host.events
      refute File.exist?(File.join(workspace, 'worktrees', '.locks', "#{slug}.creation.json"))
    end
  end

  class RegistrationExecStop < StandardError; end

  class RegistrationHost < DevWorkspaceHost::Host
    attr_accessor :responses, :active_override, :before_inventory_write, :fail_marker_verification
    attr_reader :events, :helper_invocations, :execution

    def initialize(package:, responses:, **options)
      super(**options)
      @package = package
      @responses = responses
      @events = []
      @helper_invocations = []
    end

    private

    def package_root
      @package
    end

    def active_codex
      active_override || super
    end

    def provider_argv(_entry)
      []
    end

    def run_registration_helper(package, entry)
      @helper_invocations << [package, entry.fetch('name')]
      responses.fetch(entry.fetch('name'))
    end

    def check_codex(codex)
      @events << [:checked, File.realpath(codex)]
    end

    def probe_codex_registration(codex, plan)
      @events << [:probed, File.realpath(codex), plan.digest, plan.argv]
    end

    def system!(*argv)
      portals = registry.entries.map { |entry| "workspace-portal@#{entry.fetch('name')}.service" }
      unless argv.length == 4 && argv.take(3) == ['systemctl', '--user', 'stop'] && portals.include?(argv.last)
        raise DevWorkspaceHost::Error, "unexpected registration fixture command: #{argv.inspect}"
      end
      @events << [:portal_stopped, argv.last]
    end

    def portal_service_state(_unit)
      {'ActiveState' => 'inactive', 'MainPID' => '0', 'ControlPID' => '0'}
    end

    def quiesce_sessions(**)
      @events << [:quiesced]
      []
    end

    def adopt_codex(codex)
      self.active_override = codex
      @events << [:adopted, File.realpath(codex)]
    end

    def restart_codex_consumers
      @events << [:restarted]
      registration_plans.each do |entry, plan|
        write_registration_marker(entry, File.realpath(@system_codex), plan)
      end
    end

    def write_registration_inventory(entry, plan)
      callback = before_inventory_write
      self.before_inventory_write = nil
      callback&.call
      super
    end

    def verify_registration_markers!(plans, codex)
      raise DevWorkspaceHost::Error, 'injected post-restart marker verification failure' if fail_marker_verification

      super
    end

    def wait_for_codex_sockets
      @events << [:sockets_ready]
    end

    def profile_generation
      1
    end

    def root_codex(command, root)
      @events << [:gc_root, command, root]
    end

    def exec(*argv)
      @execution = argv
      raise RegistrationExecStop
    end
  end

  def test_registration_helper_uses_exact_flags_and_stdin
    Dir.mktmpdir('workspace-agent-team-helper-test') do |directory|
      root, entry, environment = registration_workspace(directory)
      package = File.join(directory, 'package')
      command = File.join(package, 'bin/workspace-portal')
      trace = File.join(directory, 'helper-trace.json')
      FileUtils.mkdir_p(File.dirname(command))
      File.write(command, <<~RUBY)
        #!#{RbConfig.ruby}
        require 'json'
        File.write(ENV.fetch('AGENT_TEAM_HELPER_TRACE'), JSON.generate('argv' => ARGV, 'stdin' => STDIN.read))
        STDOUT.write(ENV.fetch('AGENT_TEAM_HELPER_OUTPUT'))
      RUBY
      File.chmod(0o755, command)
      output = registration_response
      old_trace = ENV['AGENT_TEAM_HELPER_TRACE']
      old_output = ENV['AGENT_TEAM_HELPER_OUTPUT']
      ENV['AGENT_TEAM_HELPER_TRACE'] = trace
      ENV['AGENT_TEAM_HELPER_OUTPUT'] = output
      host = DevWorkspaceHost::Host.new(env: environment, out: StringIO.new, err: StringIO.new)

      host.send(:registration_plan_for, entry, package:)

      invocation = JSON.parse(File.read(trace))
      assert_equal(
        [
          'agent-teams', 'registration', '--package-root', File.realpath(package),
          '--state-root', environment.fetch('DEV_WORKSPACES_STATE'), '--workspace', root
        ],
        invocation.fetch('argv')
      )
      assert_equal("{\"schema\":1}\n", invocation.fetch('stdin'))
    ensure
      ENV['AGENT_TEAM_HELPER_TRACE'] = old_trace
      ENV['AGENT_TEAM_HELPER_OUTPUT'] = old_output
    end
  end

  def test_direct_creation_journal_at_existing_size_limit_remains_readable
    Dir.mktmpdir do |directory|
      _root, _entry, environment = registration_workspace(directory)
      host = DevWorkspaceHost::Host.new(env: environment, out: StringIO.new, err: StringIO.new)
      preset = {'id' => 'delegated', 'name' => 'Full team', 'description' => 'Expanded',
                'catalogDigest' => 'a' * 64, 'teamDigest' => 'b' * 64,
                'leadModel' => 'model-1', 'leadEffort' => 'high', 'leadInstructions' => 'Coordinate.'}
      preset['members'] = 16.times.map do |index|
        {'role' => 'implementer', 'address' => "implementer#{index}",
         'model' => 'model-1', 'reasoningEffort' => 'high', 'behavior' => 'implementer',
         'purpose' => 'implementation', 'access' => 'workspace_write', 'instructions' => 'x' * 4096}
      end
      preset['roles'] = ['lead'] + preset['members'].map { |m| m['address'] }
      journal = {'schema' => 3, 'slug' => 'example', 'goal_sha256' => 'c' * 64,
                 'run_codex' => true, 'state' => 'creating', 'tmux_identity' => 'd' * 64,
                 'model' => 'model-1', 'effort' => 'high', 'direct_team' => preset}
      excess = JSON.generate(journal).bytesize + 1 - 64 * 1024
      preset['members'].each do |member|
        amount = [excess, member['instructions'].bytesize - 1].min
        member['instructions'] = member['instructions'][0, member['instructions'].bytesize - amount]
        excess -= amount
        break if excess.zero?
      end
      path = File.join(directory, 'example.creation.json')
      File.write(path, JSON.generate(journal) + "\n")
      File.chmod(0o600, path)
      assert_equal(64 * 1024, File.size(path))
      assert_equal(journal, host.send(:read_private_creation_journal!, path, 'example'))
    end
  end

  def test_direct_team_receipt_keeps_member_behavior_and_access
    Dir.mktmpdir('workspace-direct-team-receipt-test') do |directory|
      _root, _entry, environment = registration_workspace(directory)
      host = DevWorkspaceHost::Host.new(env: environment, out: StringIO.new, err: StringIO.new)
      preset = {
        'id' => 'delegated', 'name' => 'Full team', 'description' => 'Direct Codex threads',
        'catalogDigest' => 'a' * 64, 'teamDigest' => 'b' * 64,
        'leadModel' => 'gpt-6-sol', 'leadEffort' => 'high',
        'roles' => %w[lead architect0],
        'members' => [{
          'role' => 'architect', 'address' => 'architect0',
          'behavior' => 'designer', 'access' => 'read_only',
          'model' => 'gpt-6-sol', 'reasoningEffort' => 'xhigh'
        }]
      }

      assert(host.send(:valid_direct_portal_preset?, preset))
      preset['members'].first['access'] = 'workspace_write'
      refute(host.send(:valid_direct_portal_preset?, preset))

      # Current snapshots freeze instructions and access. An old architect may
      # remain read-only while a new architect can write design artifacts.
      preset['leadInstructions'] = "Coordinate the team.\n"
      preset['members'].first['purpose'] = 'design'
      preset['members'].first['instructions'] = 'Write assigned design artifacts.'
      assert(host.send(:valid_direct_portal_preset?, preset))
      preset['members'].first['access'] = 'read_only'
      assert(host.send(:valid_direct_portal_preset?, preset))
      preset['members'].first['purpose'] = 'implementation'
      refute(host.send(:valid_direct_portal_preset?, preset))
      preset['members'].first['purpose'] = 'design'
      second = preset['members'].first.merge('address' => 'architect1')
      preset['members'] << second
      preset['roles'] << 'architect1'
      assert(host.send(:valid_direct_portal_preset?, preset))
      %w[architect0 architect2 architect01].each do |address|
        second['address'] = preset['roles'][-1] = address
        refute(host.send(:valid_direct_portal_preset?, preset), address)
      end
      second['address'] = preset['roles'][-1] = 'architect1'

      path = File.join(directory, 'example.creation.json')
      File.write(path, JSON.generate(
        'schema' => 3, 'slug' => 'example', 'goal_sha256' => 'c' * 64,
        'run_codex' => true, 'state' => 'ready', 'model' => 'gpt-6-sol',
        'effort' => 'high', 'direct_team' => preset
      ))
      File.chmod(0o600, path)
      assert_equal('ready', host.send(:read_private_creation_journal!, path, 'example').fetch('state'))
    end
  end

  def test_registration_plan_rejects_unbounded_or_noncanonical_output
    Dir.mktmpdir('workspace-agent-team-plan-test') do |directory|
      package, entry, host = registration_host(directory)
      invalid = JSON.generate(
        'schema' => 1, 'policy' => 1, 'digest' => 'a' * 64,
        'argv' => ['app-server', '--listen'], 'required_native_child_threads' => 0, 'states' => []
      )
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:decode_registration_plan, invalid, entry, package)
      end
      duplicate = <<~JSON.delete("\n")
        {"schema":1,"schema":1,"policy":1,"digest":"#{'a' * 64}","argv":[],"required_native_child_threads":0,"states":[]}
      JSON
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:decode_registration_plan, duplicate, entry, package)
      end
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:decode_registration_plan, 'x' * (DevWorkspaceHost::REGISTRATION_OUTPUT_MAX_BYTES + 1), entry, package)
      end
    end
  end

  def test_registration_plan_rejects_unsorted_duplicate_or_foreign_state_inventory
    Dir.mktmpdir('workspace-agent-team-inventory-test') do |directory|
      package, entry, host = registration_host(directory)
      later = registered_state(entry.fetch('root'), package)
      earlier = registered_state(entry.fetch('root'), package).merge(
        'slug' => '0-earlier', 'creation_identity' => 'f' * 64, 'root_thread_id' => 'thread-two'
      )
      duplicate = registered_state(entry.fetch('root'), package).merge(
        'creation_identity' => 'e' * 64, 'root_thread_id' => 'thread-three'
      )
      foreign = registered_state(File.join(directory, 'other-workspace'), package)

      [[later, earlier], [later, duplicate], [foreign]].each do |states|
        payload = registration_response(states:)
        assert_raises(DevWorkspaceHost::Error) do
          host.send(:decode_registration_plan, payload, entry, package)
        end
      end
      invalid_slug = registered_state(entry.fetch('root'), package).merge('slug' => '../not-a-session')
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:decode_registration_plan, registration_response(states: [invalid_slug]), entry, package)
      end
      oversized_slug = registered_state(entry.fetch('root'), package).merge('slug' => 'a' * 257)
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:decode_registration_plan, registration_response(states: [oversized_slug]), entry, package)
      end
    end
  end

  def test_registration_helper_terminates_a_subprocess_that_exceeds_the_output_bound
    Dir.mktmpdir('workspace-agent-team-output-bound-test') do |directory|
      root, entry, environment = registration_workspace(directory)
      package = File.join(directory, 'package')
      command = File.join(package, 'bin/workspace-portal')
      pid_path = File.join(directory, 'helper.pid')
      FileUtils.mkdir_p(File.dirname(command))
      File.write(command, <<~RUBY)
        #!#{RbConfig.ruby}
        File.write(ENV.fetch('AGENT_TEAM_HELPER_PID'), Process.pid.to_s)
        STDOUT.write('x' * (4 * 1024 * 1024 + 1))
        STDOUT.flush
        sleep 30
      RUBY
      File.chmod(0o755, command)
      previous = ENV['AGENT_TEAM_HELPER_PID']
      ENV['AGENT_TEAM_HELPER_PID'] = pid_path
      host = DevWorkspaceHost::Host.new(env: environment, out: StringIO.new, err: StringIO.new)

      assert_raises(DevWorkspaceHost::Error) { host.send(:registration_plan_for, entry, package:) }
      pid = Integer(File.read(pid_path), 10)
      assert_raises(Errno::ESRCH) { Process.kill(0, pid) }
    ensure
      ENV['AGENT_TEAM_HELPER_PID'] = previous
    end
  end

  def test_run_codex_writes_private_marker_and_places_all_options_before_app_server
    Dir.mktmpdir('workspace-agent-team-run-test') do |directory|
      package, entry, host = registration_host(
        directory,
        argv: ['-c', 'agents.dw_example.config_file=/nix/store/example-role.toml', '-c', 'agents.max_concurrent_threads_per_session=1']
      )

      assert_raises(RegistrationExecStop) { host.send(:run_codex, [entry.fetch('name')]) }

      assert_includes host.events, [:gc_root, File.join(package, 'bin/workspace-portal'),
        File.join(host.send(:instance_runtime, entry).fetch(:root), 'reporting-package')]
      execution = host.execution.dup
      environment = execution.shift
      home = host.send(:codex_home, entry)
      assert_equal(home, environment.fetch('CODEX_HOME'))
      assert_equal(home, environment.fetch('CODEX_SQLITE_HOME'))
      app_server = execution.index('app-server')
      assert_equal(File.realpath(host.send(:active_codex)), execution.fetch(0))
      assert_equal(
        ['-c', 'agents.dw_example.config_file=/nix/store/example-role.toml', '-c', 'agents.max_concurrent_threads_per_session=1',
         '-c', "sqlite_home=#{JSON.generate(home)}", '-c', "log_dir=#{JSON.generate(File.join(home, 'log'))}"],
        execution[1...app_server]
      )
      assert_equal(['app-server', '--listen', "unix://#{host.send(:instance_runtime, entry).fetch(:codex)}"], execution[app_server..])
      marker = host.send(:load_registration_marker, entry)
      assert_equal(0o600, File.stat(host.send(:registration_marker_path, entry)).mode & 0o777)
      assert_equal(
        host.send(:instance_runtime, entry).fetch(:root),
        File.dirname(host.send(:registration_marker_path, entry))
      )
      refute_equal(entry.fetch('root'), File.dirname(host.send(:registration_marker_path, entry)))
      assert_equal(File.realpath(package), marker.dig('launch', 'package_root'))
      assert_equal('a' * 64, marker.dig('launch', 'digest'))
      assert_equal(host.send(:codex_storage, entry), marker.dig('launch', 'storage'))
    end
  end

  def test_run_codex_prepares_private_launch_before_consuming_one_use_grant
    %w[ready missing-database missing-rollout symlink provider-reserved registration provider storage environment marker admission].each do |fault|
      Dir.mktmpdir do |directory|
        package, entry, host = registration_host(directory)
        profile = host.instance_variable_get(:@profile)
        FileUtils.mkdir_p(File.dirname(profile))
        File.symlink(package, profile)
        host.instance_variable_get(:@env).merge!('CODEX_HOME' => '/caller-home-canary',
                                               'CODEX_SQLITE_HOME' => '/caller-sqlite-canary',
                                               'INVOCATION_ID' => 'startup-invocation')
        selection = {'enabled' => true, 'pending' => true, 'targetEnabled' => false,
                     'operationId' => '11111111-1111-4111-8111-111111111111'}
        host.define_singleton_method(:maintenance_startup_selection) { selection }
        events, consumed = [], []
        host.define_singleton_method(:maintenance_control) do |request, **_options|
          if request.fetch('action') == 'startup-launch'
            events << :grant_consumed
            consumed << request
          end
          {'status' => 'launch-consumed'}
        end
        %i[maintenance_native_admission! prepare_codex_home! provider_argv codex_storage_arguments codex_environment write_registration_marker].each do |method|
          original = host.method(method)
          host.define_singleton_method(method) do |*args|
            events << method
            injected = {'provider' => :provider_argv, 'storage' => :codex_storage_arguments,
                        'environment' => :codex_environment, 'marker' => :write_registration_marker,
                        'admission' => :maintenance_native_admission!}
            raise DevWorkspaceHost::Error, 'fixture launch preparation refused' if injected[fault] == method
            original.call(*args)
          end
        end
        home = host.send(:codex_home, entry)
        if fault == 'provider-reserved'
          host.define_singleton_method(:provider_reserved?) { |_entry| true }
          host.define_singleton_method(:provider_state) { |_entry| {'operation' => {'strategy' => 'blocked', 'stage' => 'prepared'}} }
        elsif fault == 'registration'
          host.responses = {entry.fetch('name') => '{"schema":999}'}
        end
        if %w[missing-database missing-rollout].include?(fault)
          archived = File.join(entry.fetch('root'), 'archive', 'retained')
          FileUtils.mkdir_p(archived)
          File.write(File.join(archived, 'portal.yml'), "schema: 1\ncodex:\n  thread_id: retained\n")
          if fault == 'missing-rollout'
            FileUtils.mkdir_p(home)
            File.write(File.join(home, 'state_5.sqlite'), 'fixture')
          end
        elsif fault == 'symlink'
          FileUtils.mkdir_p(File.dirname(home))
          elsewhere = File.join(directory, 'other-home')
          FileUtils.mkdir_p(elsewhere)
          File.symlink(elsewhere, home)
        end

        expected_error = fault == 'ready' ? RegistrationExecStop : DevWorkspaceHost::Error
        assert_raises(expected_error) { host.send(:run_codex, [entry.fetch('name')]) }
        assert_equal(:maintenance_native_admission!, events.first)
        unless fault == 'ready'
          assert_empty(consumed, fault)
          assert_nil(host.execution, fault)
          next
        end
        assert_equal(1, consumed.length)
        assert_equal(:grant_consumed, events.last)
        grant = consumed.fetch(0)
        assert_equal('startup-invocation', grant.fetch('invocation'))
        assert_equal(Process.pid, grant.fetch('pid'))
        assert_equal(selection.fetch('operationId'), grant.fetch('operationId'))
        assert_equal({'unit' => "workspace-codex@#{entry.fetch('name')}.service", 'workspace' => entry.fetch('root'),
                      'native' => File.realpath(host.send(:active_codex)), 'argvDigest' => 'a' * 64}, grant.fetch('grant'))
        environment, *arguments = host.execution
        assert_equal(home, environment.fetch('CODEX_HOME'))
        assert_equal(home, environment.fetch('CODEX_SQLITE_HOME'))
        assert_equal(home, environment.fetch('DEV_WORKSPACE_CODEX_HOME'))
        assert_equal(['-c', "sqlite_home=#{JSON.generate(home)}", '-c', "log_dir=#{JSON.generate(File.join(home, 'log'))}"],
                     arguments[(arguments.index('app-server') - 4)...arguments.index('app-server')])
        assert_equal(host.send(:codex_storage, entry), host.send(:load_registration_marker, entry).dig('launch', 'storage'))
      end
    end
  end

  def test_inventory_refresh_keeps_the_actual_launch_and_updates_only_the_evidence
    Dir.mktmpdir('workspace-agent-team-marker-test') do |directory|
      package_one, entry, host = registration_host(directory)
      plan_one = host.send(:registration_plan_for, entry, package: package_one)
      codex = File.realpath(host.send(:active_codex))
      host.send(:write_registration_marker, entry, codex, plan_one)
      package_two = File.join(directory, 'package-two')
      FileUtils.mkdir_p(package_two)
      state = registered_state(entry.fetch('root'), package_two)
      host.responses = { entry.fetch('name') => registration_response(states: [state]) }
      plan_two = host.send(:registration_plan_for, entry, package: package_two)

      host.send(:refresh_registration_inventory, entry, plan_two)

      marker = host.send(:load_registration_marker, entry)
      inventory = host.send(:load_registration_inventory, entry)
      assert_equal(File.realpath(package_one), marker.dig('launch', 'package_root'))
      assert_equal(File.realpath(package_two), inventory.fetch('package_root'))
      assert_equal([state], inventory.fetch('states'))
    end
  end

  def test_inventory_refresh_never_overwrites_a_newer_launch_marker
    Dir.mktmpdir('workspace-agent-team-marker-race-test') do |directory|
      package, entry, host = registration_host(directory)
      codex = File.realpath(host.send(:active_codex))
      original = host.send(:registration_plan_for, entry, package:)
      host.send(:write_registration_marker, entry, codex, original)
      refreshed = host.send(
        :decode_registration_plan, registration_response(digest: 'b' * 64), entry, package
      )
      newer = host.send(
        :decode_registration_plan, registration_response(digest: 'c' * 64), entry, package
      )
      host.before_inventory_write = proc do
        host.send(:write_registration_marker, entry, codex, newer)
      end

      host.send(:refresh_registration_inventory, entry, refreshed)

      marker = host.send(:load_registration_marker, entry)
      assert_equal('c' * 64, marker.dig('launch', 'digest'))
    end
  end

  def test_inventory_only_reconciliation_updates_evidence_without_a_restart
    Dir.mktmpdir('workspace-agent-team-inventory-reconcile-test') do |directory|
      package, entry, host = registration_host(directory)
      codex = File.realpath(host.send(:active_codex))
      plan = host.send(:registration_plan_for, entry, package:)
      host.send(:write_registration_marker, entry, codex, plan)
      state = registered_state(entry.fetch('root'), package)
      host.responses = { entry.fetch('name') => registration_response(states: [state]) }

      assert(reconcile_registration_fixture(host, package))

      refute_includes(host.events, [:restarted])
      assert_equal([state], host.send(:load_registration_inventory, entry).fetch('states'))
    end
  end

  def test_reconciliation_uses_launch_arguments_for_restart_and_keeps_strict_pending_evidence
    Dir.mktmpdir('workspace-agent-team-reconcile-test') do |directory|
      package, entry, host = registration_host(directory)
      codex = File.realpath(host.send(:active_codex))
      plan = host.send(:registration_plan_for, entry, package:)
      host.send(:write_registration_marker, entry, codex, plan)

      assert(reconcile_registration_fixture(host, package))
      refute_includes(host.events, [:restarted])

      host.responses = { entry.fetch('name') => registration_response(digest: 'b' * 64) }
      assert(reconcile_registration_fixture(host, package))
      refute_includes(host.events, [:restarted])
      assert_equal('a' * 64, host.send(:load_registration_marker, entry).dig('launch', 'digest'))

      host.responses = { entry.fetch('name') => registration_response(digest: 'b' * 64, argv: []) }
      assert(reconcile_registration_fixture(host, package))
      assert_includes(host.events, [:checked, codex])
      assert(host.events.any? { |event| event.first == :probed && event[2] == 'b' * 64 })
      assert_includes(host.events, [:quiesced])
      assert_includes(host.events, [:restarted])
      stopped = host.events.index([:portal_stopped, 'workspace-portal@example-workspace.service'])
      refute_nil(stopped)
      assert_operator(stopped, :<, host.events.index([:quiesced]))
      assert_operator(host.events.index([:quiesced]), :<, host.events.index([:restarted]))
      assert_nil(host.send(:pending_codex_update))
      marker = host.send(:load_registration_marker, entry)
      assert_equal('b' * 64, marker.dig('launch', 'digest'))

      plans = host.send(:registration_plans, package:)
      host.send(:write_pending_codex_update, package, codex, plans)
      pending = host.send(:pending_codex_update)
      assert_equal(1, pending.fetch('schema'))
      assert_equal(['example-workspace'], pending.fetch('workspaces').map { |item| item.fetch('name') })
      File.write(host.send(:pending_codex_file), "#{codex}\n")
      File.chmod(0o600, host.send(:pending_codex_file))
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:pending_codex_update) }
      assert_includes(error.message, 'forward migration is required')
    end
  end

  def test_pending_evidence_is_recomputed_after_digest_drift_and_marker_verification_failure
    Dir.mktmpdir('workspace-agent-team-pending-recompute-test') do |directory|
      package, entry, host = registration_host(directory)
      codex = File.realpath(host.send(:active_codex))
      original = host.send(:registration_plan_for, entry, package:)
      host.send(:write_registration_marker, entry, codex, original)
      host.send(:write_pending_codex_update, package, codex, [[entry, original]])
      host.responses = { entry.fetch('name') => registration_response(digest: 'b' * 64, argv: []) }
      host.fail_marker_verification = true

      assert_raises(DevWorkspaceHost::Error) do
        reconcile_registration_fixture(host, package)
      end

      pending = host.send(:pending_codex_update)
      assert_equal('b' * 64, pending.fetch('workspaces').fetch(0).fetch('registration_digest'))
      assert_includes(host.events, [:restarted])
    end
  end

  def test_reconciliation_restarts_for_a_different_binary_even_without_registered_workspaces
    Dir.mktmpdir('workspace-agent-team-empty-binary-test') do |directory|
      config = File.join(directory, 'config', 'registry.json')
      environment = host_environment(directory, config:)
      state = environment.fetch('DEV_WORKSPACES_STATE')
      package = make_package(directory, 'package', empty_pi_state_root: state)
      old_codex = make_codex(directory, 'codex-old')
      host = RegistrationHost.new(
        package:, responses: {}, env: environment,
        out: StringIO.new, err: StringIO.new
      )
      host.active_override = old_codex

      assert(reconcile_registration_fixture(host, package))

      assert_includes(host.events, [:checked, File.realpath(host.instance_variable_get(:@system_codex))])
      assert_includes(host.events, [:restarted])
      assert_equal({
        'argv' => ['pi-team-preflight', '--state-root', state],
        'absent' => %w[codex-teams monitor-operations session-communication progress-observers pi-runtime pi-questions pi-plans portal].map { |name| File.join(state, name) }
      }, JSON.parse(File.read(File.join(package, 'pi-preflight-invocation.json'))))
    end
  end

  def test_reconciliation_restarts_for_a_different_binary_with_an_unchanged_digest
    Dir.mktmpdir('workspace-agent-team-binary-test') do |directory|
      package, entry, host = registration_host(directory)
      old_codex = make_codex(directory, 'codex-old')
      plan = host.send(:registration_plan_for, entry, package:)
      host.send(:write_registration_marker, entry, File.realpath(old_codex), plan)
      host.active_override = old_codex

      assert(reconcile_registration_fixture(host, package))

      assert_includes(host.events, [:restarted])
      assert_equal('a' * 64, host.send(:load_registration_marker, entry).dig('launch', 'digest'))
      assert_equal(File.realpath(host.instance_variable_get(:@system_codex)), host.send(:load_registration_marker, entry).dig('launch', 'codex_path'))
    end
  end

  def test_registration_marker_symlink_is_a_hard_error_while_malformed_contents_require_restart
    Dir.mktmpdir('workspace-agent-team-marker-safety-test') do |directory|
      package, entry, host = registration_host(directory)
      path = host.send(:registration_marker_path, entry)
      FileUtils.mkdir_p(File.dirname(path), mode: 0o700)
      File.symlink(File.join(directory, 'elsewhere'), path)
      assert_raises(DevWorkspaceHost::Error) { host.send(:load_registration_marker, entry) }
      File.unlink(path)
      File.write(path, "{\n")
      File.chmod(0o600, path)
      assert_equal(:malformed, host.send(:load_registration_marker, entry))
      assert(host.send(:registration_restart_required?, host.send(:registration_plans, package:), File.realpath(host.send(:active_codex))))
    end
  end

  def test_portal_creation_scan_ignores_direct_team_preset_auxiliary_lifetimes
    Dir.mktmpdir('workspace-agent-team-preset-lifetime-test') do |directory|
      _package, entry, host = registration_host(directory)
      workspace = entry.fetch('root')
      slug = '2026-09-22-ready'
      creations = File.join(host.instance_variable_get(:@state), 'portal',
        "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}", 'creations')
      FileUtils.mkdir_p(creations, mode: 0o700)
      receipt_path = File.join(creations, "#{slug}.json")
      receipt = managed_portal_creation_receipt(workspace, slug, 'b' * 64, state: 'ready')
      File.write(receipt_path, JSON.generate(receipt), perm: 0o600)
      scratch = File.join(creations, '.direct-team-2363313347.json')
      payload = '{"members":['
      unchanged = lambda do
        assert_equal([], host.send(:unfinished_portal_managed_creations, entry))
        assert_nil(host.send(:require_no_unfinished_lifecycle_operations!, [entry]))
        assert_equal(payload, File.binread(scratch))
      end

      File.open(scratch, File::WRONLY | File::CREAT | File::EXCL, 0o600) do |writer|
        writer.write(payload)
        writer.flush
        stat = File.stat(scratch)
        refute writer.closed?
        unchanged.call
        after = File.stat(scratch)
        assert_equal([stat.ino, stat.size, stat.mtime, stat.mode],
          [after.ino, after.size, after.mtime, after.mode])
      end
      unchanged.call # A closed, retained preset is still auxiliary input.
      File.unlink(scratch)
      assert_equal([], host.send(:unfinished_portal_managed_creations, entry))
      assert_nil(host.send(:require_no_unfinished_lifecycle_operations!, [entry]))
      refute File.exist?(scratch)
    end
  end

  def test_portal_creation_auxiliary_preserves_managed_and_direct_lifecycle_blockers
    Dir.mktmpdir('workspace-agent-team-preset-blocker-test') do |directory|
      _package, entry, host = registration_host(directory)
      workspace = entry.fetch('root')
      slug = '2026-09-22-running'
      creations = File.join(host.instance_variable_get(:@state), 'portal',
        "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}", 'creations')
      FileUtils.mkdir_p(creations, mode: 0o700)
      scratch = File.join(creations, '.direct-team-2363313347.json')
      File.write(scratch, '{', perm: 0o600)
      path = File.join(creations, "#{slug}.json")
      managed = managed_portal_creation_receipt(workspace, slug, 'b' * 64, state: 'running')
      direct = managed.reject { |key, _| %w[agentTeamBinding agentTeamBindingDigest].include?(key) }
      direct['schema'] = 3
      direct['directTeam'] = {
        'id' => 'solo', 'name' => 'Solo', 'description' => 'Direct threads',
        'catalogDigest' => 'd' * 64, 'teamDigest' => 'e' * 64,
        'leadModel' => direct.fetch('model'), 'leadEffort' => direct.fetch('effort'),
        'roles' => ['lead'], 'members' => []
      }
      {'managed' => managed, 'direct' => direct}.each do |kind, receipt|
        %w[running paused failed].each do |state|
          receipt['state'] = state
          File.write(path, JSON.generate(receipt), perm: 0o600)
          blocker = "#{entry.fetch('name')}/#{slug} (portal #{kind} creation)"
          assert_equal([blocker], host.send(:unfinished_portal_managed_creations, entry))
          error = assert_raises(DevWorkspaceHost::Error) do
            host.send(:require_no_unfinished_lifecycle_operations!, [entry], operation: 'package switch')
          end
          assert_equal("package switch is blocked by unfinished session operations: #{blocker}; " \
            'retry the matching dev-session command first', error.message)
          assert_equal('{', File.binread(scratch))
        end
      end
    end
  end

  def test_portal_creation_auxiliary_keeps_other_names_and_receipts_strict
    Dir.mktmpdir('workspace-agent-team-preset-namespace-test') do |directory|
      _package, entry, host = registration_host(directory)
      workspace = entry.fetch('root')
      creations = File.join(host.instance_variable_get(:@state), 'portal',
        "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}", 'creations')
      FileUtils.mkdir_p(creations, mode: 0o700)
      scratch = File.join(creations, '.direct-team-2363313347.json')
      File.write(scratch, '{', perm: 0o600)
      %w[.direct-team-.json .direct-team-invalid.json .unrelated.json .direct-team-12.json.json].each do |name|
        path = File.join(creations, name)
        File.write(path, '{', perm: 0o600)
        error = assert_raises(DevWorkspaceHost::Error) do
          host.send(:unfinished_portal_managed_creations, entry)
        end
        assert_equal("portal creation receipt has an invalid filename: #{name}", error.message)
        File.unlink(path)
      end

      %w[durable direct-team-2363313347].each do |slug|
        path = File.join(creations, "#{slug}.json")
        File.write(path, '{', perm: 0o600)
        error = assert_raises(DevWorkspaceHost::Error) do
          host.send(:unfinished_portal_managed_creations, entry)
        end
        assert_equal("invalid portal creation receipt: unexpected token at '{'", error.message)
        File.write(path, '{"schema":2}', perm: 0o600)
        error = assert_raises(DevWorkspaceHost::Error) do
          host.send(:unfinished_portal_managed_creations, entry)
        end
        assert_equal("portal managed creation receipt is invalid: #{path}", error.message)
        receipt = managed_portal_creation_receipt(workspace, slug, 'b' * 64, state: 'ready')
        File.write(path, JSON.generate(receipt), perm: 0o600)
        assert_equal([], host.send(:unfinished_portal_managed_creations, entry))
        File.unlink(path)
      end
      assert_equal('{', File.binread(scratch))
    end
  end

  def test_portal_managed_creation_scan_ignores_terminal_evidence_and_blocks_open_receipts
    Dir.mktmpdir('workspace-agent-team-portal-creation-test') do |directory|
      _package, entry, host = registration_host(directory)
      workspace = entry.fetch('root')
      slug = '2026-09-22-managed'
      receipt_id = 'b' * 64
      creations = File.join(
        host.instance_variable_get(:@state), 'portal',
        "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}", 'creations'
      )
      FileUtils.mkdir_p(creations, mode: 0o700)
      File.chmod(0o700, creations)
      evidence = File.join(creations, "#{slug}.#{receipt_id}.complete.json")
      File.write(evidence, "terminal companion\n")
      File.chmod(0o600, evidence)
      receipt_path = File.join(creations, "#{slug}.json")
      receipt = managed_portal_creation_receipt(workspace, slug, receipt_id, state: 'ready')
      File.write(receipt_path, JSON.generate(receipt))
      File.chmod(0o600, receipt_path)

      assert_equal([], host.send(:unfinished_portal_managed_creations, entry))

      receipt['state'] = 'running'
      File.write(receipt_path, JSON.generate(receipt))
      File.chmod(0o600, receipt_path)
      assert_equal(
        ["#{entry.fetch('name')}/#{slug} (portal managed creation)"],
        host.send(:unfinished_portal_managed_creations, entry)
      )

      receipt['state'] = 'conflict'
      File.write(receipt_path, JSON.generate(receipt))
      File.chmod(0o600, receipt_path)
      assert_equal([], host.send(:unfinished_portal_managed_creations, entry))

      plan_request = lambda do
        {
          'kind' => 'plan', 'slug' => slug, 'source' => 'source',
          'sourceThreadId' => 'source-thread', 'sourceIdentity' => 'e' * 64,
          'planTurnId' => 'plan-turn', 'planSha256' => 'f' * 64,
          'team' => 'solo', 'catalogDigest' => 'd' * 64
        }
      end
      receipt['state'] = 'cancelled'
      receipt['validated'] = false
      receipt['request'] = plan_request.call
      File.unlink(evidence)
      File.write(receipt_path, JSON.generate(receipt))
      File.chmod(0o600, receipt_path)
      assert_equal([], host.send(:unfinished_portal_managed_creations, entry))

      File.write(evidence, "terminal companion\n")
      File.chmod(0o600, evidence)
      assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }
      File.unlink(evidence)

      receipt['request'] = managed_portal_creation_receipt(workspace, slug, receipt_id, state: 'cancelled').fetch('request')
      File.write(receipt_path, JSON.generate(receipt))
      File.chmod(0o600, receipt_path)
      assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }

      receipt['request'] = plan_request.call
      receipt['validated'] = true
      File.write(receipt_path, JSON.generate(receipt))
      File.chmod(0o600, receipt_path)
      assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }

      receipt['validated'] = false
      FileUtils.mkdir_p(File.join(workspace, 'work', slug), mode: 0o700)
      File.write(receipt_path, JSON.generate(receipt))
      File.chmod(0o600, receipt_path)
      assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }
      FileUtils.remove_dir(File.join(workspace, 'work', slug))

      File.write(File.join(creations, 'not a receipt.json'), "{}")
      File.chmod(0o600, File.join(creations, 'not a receipt.json'))
      assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }
    end
  end

  def test_portal_creation_scan_branches_schema_and_rejects_cross_kind_managed_requests
    Dir.mktmpdir('workspace-agent-team-portal-creation-schema-test') do |directory|
      _package, entry, host = registration_host(directory)
      workspace = entry.fetch('root')
      slug = '2026-09-22-managed'
      receipt_id = 'b' * 64
      creations = File.join(
        host.instance_variable_get(:@state), 'portal',
        "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}", 'creations'
      )
      FileUtils.mkdir_p(creations, mode: 0o700)
      File.chmod(0o700, creations)
      receipt_path = File.join(creations, "#{slug}.json")
      write = lambda do |receipt|
        File.write(receipt_path, JSON.generate(receipt))
        File.chmod(0o600, receipt_path)
      end

      [nil, 3, 1.0].each do |schema|
        receipt = managed_portal_creation_receipt(workspace, slug, receipt_id, state: 'ready')
        schema.nil? ? receipt.delete('schema') : receipt['schema'] = schema
        write.call(receipt)
        assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }
      end

      File.write(receipt_path, '{"schema":2,"schema":1}')
      File.chmod(0o600, receipt_path)
      assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }

      receipt = managed_portal_creation_receipt(workspace, slug, receipt_id, state: 'ready')
      receipt.fetch('request')['source'] = 'source'
      write.call(receipt)
      assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }

      receipt = managed_portal_creation_receipt(workspace, slug, receipt_id, state: 'ready')
      receipt['request'] = {
        'kind' => 'plan', 'slug' => slug, 'source' => 'source', 'sourceThreadId' => 'source-thread',
        'sourceIdentity' => 'e' * 64, 'planTurnId' => 'plan-turn', 'planSha256' => 'f' * 64,
        'team' => 'solo', 'catalogDigest' => 'd' * 64, 'goal' => 'not a plan field'
      }
      write.call(receipt)
      assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }
    end
  end

  def test_portal_creation_scan_ignores_schema_1_legacy_receipts
    Dir.mktmpdir('workspace-agent-team-portal-legacy-creation-test') do |directory|
      _package, entry, host = registration_host(directory)
      workspace = entry.fetch('root')
      slug = '2026-09-22-legacy'
      receipt_id = 'b' * 64
      creations = File.join(
        host.instance_variable_get(:@state), 'portal',
        "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}", 'creations'
      )
      FileUtils.mkdir_p(creations, mode: 0o700)
      File.chmod(0o700, creations)
      receipt_path = File.join(creations, "#{slug}.json")
      write = lambda do |receipt|
        File.write(receipt_path, JSON.generate(receipt))
        File.chmod(0o600, receipt_path)
      end

      legacy = legacy_portal_creation_receipt(workspace, slug, receipt_id)
      legacy['legacy_only'] = { 'state' => 'unvalidated' }
      File.write(receipt_path, JSON.generate(legacy))
      File.chmod(0o644, receipt_path)
      assert_equal([], host.send(:unfinished_portal_managed_creations, entry))

      legacy['state'] = 'running'
      write.call(legacy)
      assert_equal([], host.send(:unfinished_portal_managed_creations, entry))
    end
  end

  def test_portal_managed_creation_scan_accepts_independent_overrides_at_runtime_text_bounds
    Dir.mktmpdir('workspace-agent-team-portal-creation-bounds-test') do |directory|
      _package, entry, host = registration_host(directory)
      workspace = entry.fetch('root')
      slug = '2026-09-22-managed'
      receipt_id = 'b' * 64
      creations = File.join(
        host.instance_variable_get(:@state), 'portal',
        "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}", 'creations'
      )
      FileUtils.mkdir_p(creations, mode: 0o700)
      File.chmod(0o700, creations)
      receipt_path = File.join(creations, "#{slug}.json")
      write = lambda do |receipt|
        File.write(receipt_path, JSON.generate(receipt))
        File.chmod(0o600, receipt_path)
      end

      receipt = managed_portal_creation_receipt(workspace, slug, receipt_id, state: 'ready')
      receipt.fetch('request')['model'] = 'm' * DevWorkspaceHost::AGENT_TEAM_PERSISTED_SCALAR_MAX_BYTES
      receipt.fetch('request')['effort'] = 'e' * DevWorkspaceHost::AGENT_TEAM_PERSISTED_SCALAR_MAX_BYTES
      receipt.fetch('request')['goal'] = 'g' * 20_000
      write.call(receipt)
      assert_equal([], host.send(:unfinished_portal_managed_creations, entry))

      receipt.fetch('request')['model'] << 'm'
      write.call(receipt)
      assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }

      receipt = managed_portal_creation_receipt(workspace, slug, receipt_id, state: 'ready')
      receipt.fetch('request')['goal'] = 'g' * 20_000
      receipt.fetch('request')['goal'] << 'g'
      write.call(receipt)
      assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }

      receipt = managed_portal_creation_receipt(workspace, slug, receipt_id, state: 'ready')
      receipt['request'] = {
        'kind' => 'plan', 'slug' => slug, 'source' => 'source', 'sourceThreadId' => 'source-thread',
        'sourceIdentity' => 'e' * 64, 'planTurnId' => 'plan-turn', 'planSha256' => 'f' * 64,
        'team' => 'solo', 'catalogDigest' => 'd' * 64, 'effort' => 'high', 'planText' => 'p' * 20_000
      }
      write.call(receipt)
      assert_equal([], host.send(:unfinished_portal_managed_creations, entry))

      receipt.fetch('request')['planText'] << 'p'
      write.call(receipt)
      assert_raises(DevWorkspaceHost::Error) { host.send(:unfinished_portal_managed_creations, entry) }
    end
  end

  def test_agent_team_registration_contract_matches_the_published_runtime_contract
    contract = JSON.parse(
      File.read(File.expand_path('../../portal/internal/session/runtime-contract.json', __dir__))
    ).fetch('agentTeamRegistration')

    assert_equal(contract, DevWorkspaceHost::AGENT_TEAM_REGISTRATION)
    assert_equal(4 * 1024 * 1024, DevWorkspaceHost::REGISTRATION_OUTPUT_MAX_BYTES)
    assert_equal(contract.fetch('maxPersistedScalarBytes'), DevWorkspaceHost::AGENT_TEAM_PERSISTED_SCALAR_MAX_BYTES)
  end

  private

  def registration_workspace(directory)
    root = make_workspace(directory, 'workspace')
    config = File.join(directory, 'config', 'registry.json')
    entry = DevWorkspaceHost::Registry.new(config).register(
      name: 'example-workspace', root:, hostname: 'example-workspace.workspace.example.test',
      aliases: [], replace: false
    )
    [root, entry, host_environment(directory, config:)]
  end

  def reconcile_registration_fixture(host, package)
    profile = host.instance_variable_get(:@profile)
    unless File.symlink?(profile)
      FileUtils.mkdir_p(File.dirname(profile), mode: 0700)
      File.symlink(package, profile)
    end
    host.send(:with_current_generation_lock) do
      host.send(:reconcile_codex_update, defer_busy: false)
    end
  end

  def registration_host(directory, argv: ['-c', 'agents.dw_example.config_file=/nix/store/example-role.toml'])
    _root, entry, environment = registration_workspace(directory)
    package = make_package(directory, 'package')
    host = RegistrationHost.new(
      package:, responses: { entry.fetch('name') => registration_response(argv:) }, env: environment,
      out: StringIO.new, err: StringIO.new
    )
    [package, entry, host]
  end

  def registration_response(digest: 'a' * 64, argv: ['-c', 'agents.dw_example.config_file=/nix/store/example-role.toml'], states: [])
    JSON.generate(
      'schema' => 1, 'policy' => 1, 'digest' => digest, 'argv' => argv,
      'required_native_child_threads' => argv.empty? ? 0 : 1, 'states' => states
    )
  end

  def registered_state(workspace, package)
    {
      'state_revision' => 1, 'selection_revision' => 1, 'workspace' => workspace,
      'slug' => '2026-09-22-agent-team', 'removal_epoch' => 'c' * 64,
      'creation_identity' => 'd' * 64, 'root_thread_id' => 'thread-one',
      'catalog' => {
        'package_path' => File.realpath(package), 'catalog_path' => 'share/dev-workspace/agent-teams.json',
        'catalog_digest' => 'e' * 64, 'schema_version' => 3, 'metadata_schema' => 1,
        'generator' => { 'identity' => 'dev-workspace.agent-teams', 'version' => 1, 'canonicalization' => 'nix-json-v1' },
        'native_adapter' => { 'identity' => 'codex-native-roles', 'version' => 1 },
        'capacity' => { 'required_native_child_threads' => 1 }
      }
    }
  end

  def managed_portal_creation_receipt(workspace, slug, receipt_id, state:)
    binding_digest = 'a' * 64
    {
      'schema' => 2, 'workspace' => workspace, 'receiptId' => receipt_id,
      'deletionHistorySha256' => 'c' * 64, 'attempt' => 1, 'state' => state,
      'phase' => 'Creating', 'startedAt' => '2026-09-22T12:00:00Z',
      'updatedAt' => '2026-09-22T12:00:00Z', 'validated' => true,
      'model' => 'model-lead', 'effort' => 'high',
      'agentTeamBinding' => "v1.eyJ4IjoieSJ9.#{binding_digest}",
      'agentTeamBindingDigest' => binding_digest,
      'request' => {
        'kind' => 'new', 'slug' => slug, 'goal' => 'Create managed session',
        'team' => 'solo', 'catalogDigest' => 'd' * 64
      }
    }
  end

  def direct_portal_creation_receipt(receipt)
    receipt = Marshal.load(Marshal.dump(receipt))
    receipt.delete('agentTeamBinding')
    receipt.delete('agentTeamBindingDigest')
    receipt['schema'] = 3
    receipt['directTeam'] = {
      'id' => receipt.fetch('request').fetch('team'), 'name' => 'Solo', 'description' => 'Direct threads',
      'catalogDigest' => receipt.fetch('request').fetch('catalogDigest'), 'teamDigest' => 'b' * 64,
      'leadModel' => receipt.fetch('model'), 'leadEffort' => receipt.fetch('effort'),
      'roles' => ['lead'], 'members' => []
    }
    receipt
  end

  def legacy_portal_creation_receipt(workspace, slug, receipt_id)
    {
      'schema' => 1, 'workspace' => workspace, 'receiptId' => receipt_id,
      'deletionHistorySha256' => 'c' * 64, 'attempt' => 1, 'state' => 'ready',
      'phase' => 'Creating', 'startedAt' => '2026-09-22T12:00:00Z',
      'updatedAt' => '2026-09-22T12:00:00Z', 'validated' => true,
      'request' => { 'kind' => 'new', 'slug' => slug, 'goal' => 'Create unmanaged session' }
    }
  end
end

class WorkspaceHostTest < Minitest::Test
  def test_reporting_startup_argv_is_exact_and_requires_same_binary_idle_restart
    Dir.mktmpdir do |directory|
      package, entry, host = registration_host(directory, argv: [])
      codex = File.realpath(host.send(:active_codex))
      old_plan = host.send(:registration_plan_for, entry, package:)
      host.send(:write_registration_marker, entry, codex, old_plan)
      profile = host.instance_variable_get(:@profile)
      state = host.instance_variable_get(:@state)
      values = [
        ['command', File.join(package, 'bin/workspace-portal')],
        ['args', ['team-mcp', '--user-state-root', state, '--workspace', entry.fetch('root'), '--host-profile', profile]],
        ['required', true], ['enabled_tools', ['report_to_lead']], ['tools.report_to_lead.approval_mode', 'approve']
      ]
      argv = values.flat_map { |key, value| ['-c', "mcp_servers.team_reporting.#{key}=#{JSON.generate(value)}"] }
      contract = File.join(package, 'share/workspace-portal/runtime-contract.json')
      data = JSON.parse(File.read(contract))
      data['workspaceReportingPolicy'] = 1
      File.write(contract, JSON.generate(data))
      host.responses = { entry.fetch('name') => registration_response(digest: 'b' * 64, argv:) }
      plan = host.send(:registration_plan_for, entry, package:)
      assert_equal(argv, plan.argv)
      assert(host.send(:registration_restart_required?, [[entry, plan]], codex))
      [[], argv + ['-c', 'mcp_servers.unrelated.command="bad"'],
       argv.map { |v| v.sub('team_reporting.command', 'foreign.command') },
       argv.map { |v| v.sub('report_to_lead', 'another_tool') },
       argv.map { |v| v.sub(profile, '/foreign/profile') },
       argv + argv].each do |bad|
        host.responses = { entry.fetch('name') => registration_response(argv: bad) }
        assert_raises(DevWorkspaceHost::Error) { host.send(:registration_plan_for, entry, package:) }
      end
    end
  end
end

class WorkspaceHostTest < Minitest::Test
  def test_reporting_registration_helper_receives_custom_stable_profile
    Dir.mktmpdir do |directory|
      package, entry, host = registration_host(directory, argv: [])
      profile = File.join(directory, 'custom-profile')
      host.instance_variable_set(:@profile, profile)
      contract = File.join(package, 'share/workspace-portal/runtime-contract.json')
      data = JSON.parse(File.read(contract)).merge('workspaceReportingPolicy' => 1)
      File.write(contract, JSON.generate(data))
      trace = File.join(directory, 'helper-arguments')
      helper = File.join(package, 'bin/workspace-portal')
      response = JSON.generate(registration_response(argv: []))
      File.write(helper, "#!/bin/sh\nprintf '%s\\n' \"$@\" > #{trace.shellescape}\ncat >/dev/null\nprintf '%s' #{response.shellescape}\n")
      File.chmod(0o700, helper)
      DevWorkspaceHost::Host.instance_method(:run_registration_helper).bind_call(host, package, entry)
      argv = File.readlines(trace, chomp: true)
      assert_equal profile, argv.fetch(argv.index('--host-profile') + 1)
      assert_equal entry['root'], argv.fetch(argv.index('--workspace') + 1)
      assert_equal package, argv.fetch(argv.index('--package-root') + 1)
      assert_equal 'registration', argv[1]
    end
  end
end
