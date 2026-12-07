# frozen_string_literal: true

require_relative '../support/workspace_host_test_case'
require_relative '../fixtures/native_reporting_restart_guard'

class NativeReportingRestartGuardTestHost < DevWorkspaceHost::Host
  attr_reader :counts, :system_observations

  def configure(package:, state:, profile:, parent:, native:, processes:, marker:)
    @package = package
    @state = state
    @profile = profile
    @parent = parent
    @native = native
    @processes = processes
    @marker = marker
    @faults = {}
    @counts = Hash.new(0)
    @system_observations = 0
    self
  end

  def inject(pid, field, call, value)
    @faults[[pid, field, call]] = value
  end

  private

  def package_root = @package
  def provider_native_binary = @native
  def load_registration_marker(_entry) = @marker

  def capture!(*arguments)
    expected = ['systemctl', '--user', 'show', 'workspace-codex@fixture.service',
      '--property=MainPID,ControlGroup']
    raise 'unexpected system observation' unless arguments == expected

    @system_observations += 1
    "MainPID=#{@parent}\nControlGroup=/fixture.service\n"
  end

  def provider_process_parent(pid) = observation(pid, :parent)
  def provider_process_binary(pid) = observation(pid, :executable)
  def provider_process_arguments(pid) = observation(pid, :arguments)

  def observation(pid, field)
    key = [pid, field]
    @counts[key] += 1
    value = @faults.delete([pid, field, @counts[key]])
    raise value if value.is_a?(Exception)
    return value unless value.nil?

    @processes.fetch(pid).fetch(field)
  end
end

class WorkspaceHostTest < Minitest::Test
  def test_native_reporting_restart_guard_discards_only_vanished_discovery_candidates
    with_restart_guard_probe do |fixture|
      processes = fixture.fetch(:processes)
      [401, 402, 403].each do |pid|
        processes[pid] = {parent: fixture.fetch(:parent), executable: '/vanished/helper',
          arguments: ['/vanished/helper']}
      end
      fixture.fetch(:host).inject(401, :parent, 1, Errno::ENOENT.new)
      fixture.fetch(:host).inject(402, :executable, 1, Errno::ESRCH.new)
      fixture.fetch(:host).inject(403, :arguments, 1, Errno::ENOENT.new)

      result = run_restart_guard_probe(fixture, candidates: [fixture.fetch(:reporting_pid),
        fixture.fetch(:unrelated_pid), 401, 402, 403])
      assert_equal({reporting: 1, unrelated: 1}, result)
      assert_equal 2, fixture.fetch(:host).system_observations
      assert_equal 1, fixture.fetch(:host).counts[[401, :parent]]
      assert_equal 1, fixture.fetch(:host).counts[[402, :executable]]
      assert_equal 1, fixture.fetch(:host).counts[[403, :arguments]]
    end
  end

  def test_native_reporting_restart_guard_requires_each_exact_live_witness
    [
      [:reporting, /reporting witness unavailable/],
      [:unrelated, /unrelated witness unavailable/],
      [:native, /native executable changed/]
    ].each do |role, message|
      with_restart_guard_probe do |fixture|
        case role
        when :reporting
          fixture.fetch(:processes).fetch(fixture.fetch(:reporting_pid))[:executable] = '/wrong/reporting'
        when :unrelated
          fixture.fetch(:processes).fetch(fixture.fetch(:unrelated_pid))[:arguments] = ['/wrong/unrelated']
        when :native
          fixture.fetch(:processes).fetch(fixture.fetch(:parent))[:executable] = '/wrong/native'
        end
        error = assert_raises(NativeReportingRestartGuard::ProbeError) do
          run_restart_guard_probe(fixture)
        end
        assert_match message, error.message
      end
    end
  end

  def test_native_reporting_restart_guard_rejects_required_witness_drift
    [
      [:parent, 999],
      [:executable, '/changed/reporting'],
      [:arguments, ['/changed/reporting']]
    ].each do |field, value|
      with_restart_guard_probe do |fixture|
        fixture.fetch(:host).inject(fixture.fetch(:reporting_pid), field,
          field == :parent ? 3 : 2, value)
        error = assert_raises(NativeReportingRestartGuard::ProbeError) do
          run_restart_guard_probe(fixture)
        end
        assert_match(/before positive ownership: required reporting witness (unavailable|changed)/,
          error.message)
      end
    end

    with_restart_guard_probe do |fixture|
      fixture.fetch(:host).inject(fixture.fetch(:reporting_pid), :parent, 3, Errno::ENOENT.new)
      error = assert_raises(NativeReportingRestartGuard::ProbeError) do
        run_restart_guard_probe(fixture)
      end
      assert_match(/before positive ownership: required reporting witness unavailable/, error.message)
    end

    with_restart_guard_probe do |fixture|
      fixture.fetch(:host).inject(fixture.fetch(:unrelated_pid), :parent, 10, Errno::ESRCH.new)
      error = assert_raises(NativeReportingRestartGuard::ProbeError) do
        run_restart_guard_probe(fixture)
      end
      assert_match(/after negative ownership: required unrelated witness unavailable/, error.message)
    end
  end

  def test_native_reporting_restart_guard_propagates_nonvanish_discovery_errors
    [Errno::EACCES.new, ArgumentError.new('malformed status')].each do |failure|
      with_restart_guard_probe do |fixture|
        pid = 401
        fixture.fetch(:processes)[pid] = {parent: fixture.fetch(:parent),
          executable: '/candidate/helper', arguments: ['/candidate/helper']}
        fixture.fetch(:host).inject(pid, :executable, 1, failure)
        observed = assert_raises(failure.class) do
          run_restart_guard_probe(fixture,
            candidates: [fixture.fetch(:reporting_pid), fixture.fetch(:unrelated_pid), pid])
        end
        assert_equal failure.message, observed.message
      end
    end
  end

  private

  def with_restart_guard_probe
    Dir.mktmpdir('native-reporting-restart-guard') do |directory|
      workspace = make_workspace(directory, 'workspace')
      package = make_package(directory, 'package')
      contract_path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path)).merge('workspaceReportingPolicy' => 1)
      File.write(contract_path, JSON.generate(contract))
      state = File.join(directory, 'state')
      profile = File.join(directory, 'profile')
      parent = 100
      reporting_pid = 200
      unrelated_pid = 300
      native = '/native/codex'
      entry = {'name' => 'fixture', 'root' => workspace}
      host = NativeReportingRestartGuardTestHost.allocate
      host.instance_variable_set(:@state, state)
      host.instance_variable_set(:@profile, profile)
      reporting = host.send(:reporting_server_invocation, entry, package:)
      unrelated = ['/fixture/helper', '-test.run=^TestNativeReportingHelper$', '--', 'team-mcp',
        '--user-state-root', state, '--workspace', workspace, '--host-profile', profile]
      values = [['command', reporting.first], ['args', reporting.drop(1)], ['required', true],
        ['enabled_tools', ['report_to_lead']], ['tools.report_to_lead.approval_mode', 'approve']]
      registration_argv = values.flat_map do |key, value|
        ['-c', "mcp_servers.team_reporting.#{key}=#{JSON.generate(value)}"]
      end
      marker = {'launch' => {'package_root' => package, 'argv' => registration_argv}}
      processes = {
        parent => {executable: native, arguments: [native, 'app-server']},
        reporting_pid => {parent:, executable: reporting.first, arguments: reporting},
        unrelated_pid => {parent:, executable: unrelated.first, arguments: unrelated}
      }
      host.configure(package:, state:, profile:, parent:, native:, processes:, marker:)
      yield({host:, entry:, parent:, reporting_pid:, unrelated_pid:, reporting:, unrelated:, processes:})
    end
  end

  def run_restart_guard_probe(fixture, candidates: nil)
    candidates ||= [fixture.fetch(:reporting_pid), fixture.fetch(:unrelated_pid)]
    NativeReportingRestartGuard.probe!(host: fixture.fetch(:host), entry: fixture.fetch(:entry),
      candidate_pids: candidates, parent: fixture.fetch(:parent), expected_native: '/native/codex',
      reporting_invocation: fixture.fetch(:reporting), unrelated_invocation: fixture.fetch(:unrelated),
      inventory: {'blockers' => [], 'threads' => []})
  end
end
