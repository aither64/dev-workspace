# frozen_string_literal: true

# Disposable native integration only: systemd/cgroup membership is supplied by
# the fixture. Executable, argv and parent identities come from real /proc data.
module NativeReportingRestartGuard
  class ProbeError < StandardError; end

  module_function

  def candidate_tuple(host, pid, parent)
    first_parent = host.send(:provider_process_parent, pid)
    return unless first_parent == parent

    executable = host.send(:provider_process_binary, pid)
    arguments = host.send(:provider_process_arguments, pid)
    final_parent = host.send(:provider_process_parent, pid)
    return unless final_parent == parent

    {pid:, parent:, executable:, arguments: arguments.dup.freeze}.freeze
  end

  def discover_candidate(host, pid, parent)
    candidate_tuple(host, pid, parent)
  rescue Errno::ENOENT, Errno::ESRCH
    nil
  end

  def required_native(host, parent, expected, stage)
    executable = host.send(:provider_process_binary, parent)
    arguments = host.send(:provider_process_arguments, parent)
    raise ProbeError, "#{stage}: native executable changed" unless executable == expected

    {pid: parent, executable:, arguments: arguments.dup.freeze}.freeze
  rescue Errno::ENOENT, Errno::ESRCH => error
    raise ProbeError, "#{stage}: native witness unavailable (#{error.class.name})"
  end

  def require_native_unchanged!(host, witness, expected, stage)
    current = required_native(host, witness.fetch(:pid), expected, stage)
    raise ProbeError, "#{stage}: native witness changed" unless current == witness
  end

  def require_child_unchanged!(host, witness, stage)
    current = candidate_tuple(host, witness.fetch(:pid), witness.fetch(:parent))
    raise ProbeError, "#{stage}: required #{witness.fetch(:role)} witness unavailable" unless current

    expected = witness.reject { |key, _| key == :role }
    raise ProbeError, "#{stage}: required #{witness.fetch(:role)} witness changed" unless current == expected
  rescue Errno::ENOENT, Errno::ESRCH => error
    raise ProbeError, "#{stage}: required #{witness.fetch(:role)} witness unavailable (#{error.class.name})"
  end

  def require_witnesses_unchanged!(host, native_witness, reporting, unrelated, expected_native, stage)
    require_native_unchanged!(host, native_witness, expected_native, stage)
    reporting.each { |witness| require_child_unchanged!(host, witness, stage) }
    unrelated.each { |witness| require_child_unchanged!(host, witness, stage) }
  end

  def probe!(host:, entry:, candidate_pids:, parent:, expected_native:, reporting_invocation:,
             unrelated_invocation:, inventory:)
    candidates = candidate_pids.uniq.filter_map { |pid| discover_candidate(host, pid, parent) }
    reporting = candidates.filter_map do |candidate|
      next unless candidate.fetch(:executable) == reporting_invocation.first &&
                  candidate.fetch(:arguments) == reporting_invocation

      candidate.merge(role: 'reporting').freeze
    end
    unrelated = candidates.filter_map do |candidate|
      next unless candidate.fetch(:executable) == unrelated_invocation.first &&
                  candidate.fetch(:arguments) == unrelated_invocation

      candidate.merge(role: 'unrelated').freeze
    end
    raise ProbeError, 'discovery: reporting witness unavailable' if reporting.empty?
    raise ProbeError, 'discovery: unrelated witness unavailable' if unrelated.empty?

    native_witness = required_native(host, parent, expected_native, 'discovery')
    membership = []
    host.define_singleton_method(:provider_cgroup_processes) { |_| membership.dup }

    require_witnesses_unchanged!(host, native_witness, reporting, unrelated, expected_native,
      'before positive ownership')
    membership.replace([parent, *reporting.map { |witness| witness.fetch(:pid) }])
    host.send(:require_provider_restart_safe!, entry, inventory)
    require_witnesses_unchanged!(host, native_witness, reporting, unrelated, expected_native,
      'after positive ownership')

    require_witnesses_unchanged!(host, native_witness, reporting, unrelated, expected_native,
      'before negative ownership')
    membership.replace([parent, *reporting.map { |witness| witness.fetch(:pid) },
      *unrelated.map { |witness| witness.fetch(:pid) }])
    begin
      host.send(:require_provider_restart_safe!, entry, inventory)
      raise ProbeError, 'negative ownership: unrelated helper incorrectly accepted'
    rescue DevWorkspaceHost::Error => error
      raise unless error.message.include?('additional or unproved processes')
    end
    require_witnesses_unchanged!(host, native_witness, reporting, unrelated, expected_native,
      'after negative ownership')

    {reporting: reporting.length, unrelated: unrelated.length}.freeze
  end

  def parse_vector(value, label)
    vector = JSON.parse(value)
    unless vector.is_a?(Array) && !vector.empty? &&
           vector.all? { |item| item.is_a?(String) && !item.empty? && !item.include?("\0") }
      raise ProbeError, "invalid #{label} vector"
    end

    vector
  rescue JSON::ParserError
    raise ProbeError, "invalid #{label} vector"
  end

  def run_cli!(arguments)
    host_path, workspace, state, profile, package, native, parent_text, reporting_text, unrelated_text = arguments
    raise ProbeError, 'invalid probe arguments' unless arguments.length == 9

    load host_path
    parent = Integer(parent_text, 10)
    reporting_argv = parse_vector(reporting_text, 'reporting registration')
    unrelated_invocation = parse_vector(unrelated_text, 'unrelated helper')
    host = DevWorkspaceHost::Host.allocate
    host.instance_variable_set(:@state, state)
    host.instance_variable_set(:@profile, profile)
    host.instance_variable_set(:@runtime, File.join(workspace, 'runtime'))
    host.define_singleton_method(:package_root) { package }
    host.define_singleton_method(:provider_native_binary) { File.realpath(native) }
    host.define_singleton_method(:capture!) do |*observed|
      expected = ['systemctl', '--user', 'show', 'workspace-codex@fixture.service',
        '--property=MainPID,ControlGroup']
      raise 'unexpected system observation' unless observed == expected

      "MainPID=#{parent}\nControlGroup=/fixture.service\n"
    end
    entry = {'name' => 'fixture', 'root' => workspace}
    plan = DevWorkspaceHost::RegistrationPlan.new(package_root: package, argv: reporting_argv,
      digest: 'a' * 64, policy: 1, required_native_child_threads: 0, states: [])
    host.send(:write_registration_marker, entry, native, plan)
    candidate_pids = Dir.glob('/proc/[0-9]*/status').map { |path| Integer(path.split('/')[2], 10) }
    reporting_invocation = host.send(:reporting_server_invocation, entry, package:)
    result = probe!(host:, entry:, candidate_pids:, parent:,
      expected_native: host.send(:provider_native_binary), reporting_invocation:,
      unrelated_invocation:, inventory: {'blockers' => [], 'threads' => []})
    puts "proved #{result.fetch(:reporting)} actual daemon reporting helper(s); " \
      "#{result.fetch(:unrelated)} exact unrelated MCP helper(s) block restart"
  end
end

NativeReportingRestartGuard.run_cli!(ARGV.dup) if $PROGRAM_NAME == __FILE__
