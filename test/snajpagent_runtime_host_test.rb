# frozen_string_literal: true

require 'fileutils'
require 'minitest/autorun'
require 'tmpdir'
require_relative '../libexec/workspace-snajpagent-update-host'

class SnajpagentRuntimeHostTest < Minitest::Test
  Host = WorkspaceSnajpagentHost
  INSTANCE = '11111111-2222-4333-8444-555555555555'
  REQUEST = '11111111-2222-4333-8444-aaaaaaaaaaaa'
  NEXT_REQUEST = '11111111-2222-4333-8444-bbbbbbbbbbbb'
  BOOT = '11111111-2222-4333-8444-cccccccccccc'
  COLD_BOOT = '11111111-2222-4333-8444-dddddddddddd'
  INVOCATION = '1' * 32
  UNIT = "workspace-snajpagent-session@#{INSTANCE}.service"
  GROUP = "/system.slice/#{UNIT}"

  class FakeManager
    attr_reader :starts, :stops, :observations, :cgroup_checks
    attr_accessor :state, :empty, :on_start, :on_stop

    def initialize
      @starts, @stops = [], []
      @observations, @cgroup_checks = 0, 0
      @state = {
        'boot_id' => BOOT, 'active_state' => 'inactive', 'job' => '',
        'invocation_id' => nil, 'main_pid' => 0, 'control_group' => ''
      }
      @empty = true
    end

    def observe(unit)
      raise 'unexpected unit' unless unit == UNIT

      @observations += 1
      state.dup
    end

    def empty?(unit)
      raise 'unexpected unit' unless unit == UNIT

      @cgroup_checks += 1
      empty
    end

    def start(unit)
      starts << unit
      on_start&.call
    end

    def stop(unit)
      stops << unit
      on_stop&.call
    end

    def running(invocation = INVOCATION)
      state.merge!('invocation_id' => invocation, 'active_state' => 'active',
                   'main_pid' => 123, 'control_group' => GROUP, 'job' => '')
      self.empty = false
    end

    def terminal
      state.merge!('invocation_id' => nil, 'active_state' => 'inactive',
                   'main_pid' => 0, 'control_group' => '', 'job' => '')
    end
  end

  def setup
    @root = Dir.mktmpdir('snajpagent-runtime-host-')
    @owner_storage = File.join(@root, 'owner')
    @host_storage = File.join(@root, 'host')
    @instance = File.join(@owner_storage, 'instances', INSTANCE)
    @store_root = File.join(@root, 'store')
    @package = File.join(@store_root, "#{'a' * 32}-fixture")
    [@host_storage, File.join(@instance, 'tmp'), File.join(@instance, 'var-tmp'),
     File.join(@package, 'bin'), File.join(@package, 'share/dev-workspace')].each do |directory|
      FileUtils.mkdir_p(directory, mode: 0o700)
    end
    @marker = File.join(@package, 'share/dev-workspace/snajpagent-runtime.json')
    File.write(@marker, JSON.generate(Host::CAPABILITY))
    @entry = File.join(@package, 'bin/workspace-portal')
    File.write(@entry, "#!/bin/sh\nexit 0\n")
    File.chmod(0o700, @entry)
    @manager = FakeManager.new
    @controller = Host::Controller.new(owner_uid: Process.uid, state_root: @owner_storage,
                                       host_state: @host_storage, manager: @manager, receipt_uid: Process.uid,
                                       store_root: @store_root)
  end

  def teardown
    FileUtils.remove_entry(@root)
  end

  def publish(request = REQUEST, **overrides)
    body = {
      schema: 1, workspace: @root, slug: '2026-12-11-fixture',
      session_incarnation: '1' * 64, binding_revision: 1,
      instance_id: INSTANCE, request_id: request, app_store_path: @package
    }.merge(overrides)
    write_launch(request, JSON.generate(body) + "\n")
  end

  def write_launch(request, bytes)
    destination = File.join(@instance, 'requests', request)
    FileUtils.mkdir_p(destination, mode: 0o700)
    File.symlink(@package, File.join(destination, 'package-root')) unless File.symlink?(File.join(destination, 'package-root'))
    path = File.join(destination, 'launch.json')
    File.write(path, bytes)
    File.chmod(0o600, path)
    Digest::SHA256.hexdigest(bytes)
  end

  def host_file(name)
    File.join(@host_storage, INSTANCE, name)
  end

  def operate(verb, digest, request = REQUEST, **ref)
    @controller.call(verb, INSTANCE, request, digest, **ref)
  end

  def fail_ledger_rename(after: false)
    rename = File.method(:rename)
    ledger_path = host_file('requests.json')
    File.define_singleton_method(:rename) do |path, destination|
      raise Errno::EIO if destination == ledger_path && !after

      rename.call(path, destination)
      raise Errno::EIO if destination == ledger_path
    end
    yield
  ensure
    File.define_singleton_method(:rename, rename)
  end

  def test_publishes_exact_snapshot_and_intent_before_native_start
    digest = publish
    @manager.on_start = lambda do
      assert_equal digest, Digest::SHA256.file(host_file('launch.json')).hexdigest
      stored = JSON.parse(File.read(host_file('requests.json')))
      assert_equal REQUEST, stored.fetch('current')
      assert_equal digest, stored.fetch('requests').fetch(REQUEST).fetch('digest')
      @manager.running
    end

    first = operate('start', digest)
    assert_equal 'running', first.fetch('outcome')
    assert_equal [BOOT, INVOCATION, GROUP, 123], first.values_at('boot_id', 'invocation_id', 'control_group', 'main_pid')
    assert_equal first, operate('start', digest)
    receipt = File.read(host_file('requests.json'))
    assert_equal first, operate('inspect', digest)
    assert_equal receipt, File.read(host_file('requests.json'))
    assert_equal [UNIT], @manager.starts
    assert_empty @manager.stops
  end

  def test_lost_start_reply_reconciles_without_resubmitting
    digest = publish
    @manager.on_start = -> { raise Host::Unavailable, 'manager_unavailable' }
    assert_equal 'unknown', operate('start', digest).fetch('outcome')
    assert_equal 'unknown', operate('start', digest).fetch('outcome')
    assert_equal 'unknown', operate('inspect', digest).fetch('outcome')
    successor = publish(NEXT_REQUEST, replaces_request_id: REQUEST)
    assert_equal 'rejected', operate('start', successor, NEXT_REQUEST).fetch('outcome')
    assert_equal [UNIT], @manager.starts

    @manager.running
    receipt = File.read(host_file('requests.json'))
    assert_equal 'running', operate('inspect', digest).fetch('outcome')
    assert_equal receipt, File.read(host_file('requests.json'))
    assert_equal 'running', operate('start', digest).fetch('outcome')
    assert_equal INVOCATION, JSON.parse(File.read(host_file('requests.json'))).dig('requests', REQUEST, 'invocation_id')
    assert_equal [UNIT], @manager.starts
  end

  def test_stop_requires_exact_ref_and_successor_requires_drain
    digest = publish
    next_digest = publish(NEXT_REQUEST, replaces_request_id: REQUEST)
    @manager.on_start = -> { @manager.running }
    operate('start', digest)
    ref = { boot: BOOT, invocation: INVOCATION }
    @manager.running('2' * 32)
    assert_equal 'rejected', operate('stop', digest, **ref).fetch('outcome')
    @manager.running
    assert_equal 'rejected', operate('stop', digest, **ref.merge(boot: INSTANCE)).fetch('outcome')
    assert_empty @manager.stops

    @manager.on_stop = lambda do
      @manager.terminal
      raise Host::Unavailable, 'manager_unavailable'
    end
    assert_equal 'unknown', operate('stop', digest, **ref).fetch('outcome')
    assert_equal [UNIT], @manager.stops
    assert_equal 'rejected', operate('start', next_digest, NEXT_REQUEST).fetch('outcome')
    assert_equal [UNIT], @manager.starts

    @manager.empty = true
    assert_equal 'stopped', operate('stop', digest, **ref).fetch('outcome')
    assert_equal [UNIT], @manager.stops
    changed = publish(NEXT_REQUEST, replaces_request_id: REQUEST, binding_revision: 2)
    assert_equal 'rejected', operate('start', changed, NEXT_REQUEST).fetch('outcome')
    next_digest = publish(NEXT_REQUEST, replaces_request_id: REQUEST)
    @manager.on_start = -> { @manager.running }
    assert_equal 'unknown', operate('start', next_digest, NEXT_REQUEST).fetch('outcome')
    @manager.running('3' * 32)
    assert_equal 'running', operate('start', next_digest, NEXT_REQUEST).fetch('outcome')
    assert_equal 'stopped', operate('stop', digest, **ref).fetch('outcome')
    assert_equal [UNIT, UNIT], @manager.starts
    assert_equal [UNIT], @manager.stops
    assert_path_exists File.join(@instance, 'tmp')
    assert_path_exists File.join(@instance, 'var-tmp')
  end

  def assert_current(digest, outcome, reads:, observations:, cgroups:, request: REQUEST,
                     boot: BOOT, invocation: INVOCATION, error: nil)
    paths = %w[host.lock launch.json requests.json].map { |file| host_file(file) }
    files = paths.map { |path| [File.binread(path), File.stat(path).ino, File.mtime(path)] }
    effects = [@manager.starts.dup, @manager.stops.dup]
    before = [@manager.observations, @manager.cgroup_checks]
    operations = []
    trace = TracePoint.new(:call) do |event|
      if event.defined_class == Host::HostState && %i[read publish].include?(event.method_id)
        operations << event.method_id
      end
    end
    result = trace.enable { operate('inspect-current', digest, request, boot: boot, invocation: invocation) }
    assert_equal [before[0] + observations, before[1] + cgroups], [@manager.observations, @manager.cgroup_checks]
    assert_equal Array.new(reads, :read), operations
    assert_equal files, paths.map { |path| [File.binread(path), File.stat(path).ino, File.mtime(path)] }
    assert_equal effects, [@manager.starts, @manager.stops]
    base = { 'schema' => 1, 'instance_id' => INSTANCE, 'request_id' => request, 'digest' => digest,
             'outcome' => outcome }
    expected = if error
                 base.merge('error_code' => error)
               else
                 base.merge('boot_id' => boot, 'invocation_id' => invocation, 'control_group' => GROUP)
               end
    expected['main_pid'] = 123 if outcome == 'running'
    assert_equal expected, result
  end

  def test_inspect_current_refuses_a_replayed_predecessor_after_its_successor_stops
    digest = publish
    @manager.on_start = -> { @manager.running }
    assert_equal 'running', operate('start', digest).fetch('outcome')
    assert_current(digest, 'running', reads: 1, observations: 1, cgroups: 0)
    ref = { boot: BOOT, invocation: INVOCATION }
    @manager.on_stop = lambda do
      @manager.terminal
      @manager.empty = true
    end
    drained = operate('stop', digest, **ref)
    assert_equal 'stopped', drained.fetch('outcome')

    next_digest = publish(NEXT_REQUEST, replaces_request_id: REQUEST)
    next_invocation = '2' * 32
    @manager.on_start = -> { @manager.running(next_invocation) }
    assert_equal 'running', operate('start', next_digest, NEXT_REQUEST).fetch('outcome')
    assert_current(digest, 'rejected', reads: 1, observations: 0, cgroups: 0, error: 'noncurrent_request')
    assert_equal drained, operate('inspect', digest)
    assert_equal 'stopped', operate('stop', next_digest, NEXT_REQUEST, boot: BOOT,
                                     invocation: next_invocation).fetch('outcome')
    assert_current(next_digest, 'stopped', reads: 1, observations: 1, cgroups: 1,
                   request: NEXT_REQUEST, invocation: next_invocation)
    assert_current(digest, 'rejected', reads: 1, observations: 0, cgroups: 0, error: 'noncurrent_request')
    assert_equal drained, operate('inspect', digest)
    assert_equal drained, operate('start', digest)
    assert_equal drained, operate('stop', digest, **ref)
    assert_equal [UNIT, UNIT], @manager.starts
    assert_equal [UNIT, UNIT], @manager.stops
  end

  def test_inspect_current_checks_fresh_active_and_terminal_identity
    digest = publish
    @manager.on_start = -> { @manager.running }
    assert_equal 'running', operate('start', digest).fetch('outcome')
    assert_current('f' * 64, 'rejected', reads: 1, observations: 0, cgroups: 0,
                   error: 'request_digest_mismatch')
    assert_current(digest, 'rejected', reads: 1, observations: 0, cgroups: 0, boot: INSTANCE,
                   error: 'stale_inspection_reference')
    assert_current(digest, 'rejected', reads: 1, observations: 0, cgroups: 0, invocation: '2' * 32,
                   error: 'stale_inspection_reference')
    File.open(host_file('host.lock'), File::RDWR) do |lock|
      assert lock.flock(File::LOCK_EX | File::LOCK_NB)
      assert_current(digest, 'unknown', reads: 0, observations: 0, cgroups: 0, error: 'instance_busy')
      assert lock.flock(File::LOCK_SH)
      assert_current(digest, 'running', reads: 1, observations: 1, cgroups: 0)
    end

    held = { reads: 1, observations: 1, cgroups: 0, error: 'current_invocation_unproved' }
    { 'job' => '42', 'main_pid' => 0, 'invocation_id' => '2' * 32, 'control_group' => '',
      'active_state' => 'deactivating', 'boot_id' => INSTANCE }.each do |property, other|
      saved = @manager.state.fetch(property)
      @manager.state[property] = other
      assert_current(digest, 'unknown', **held)
      @manager.state[property] = saved
    end

    @manager.terminal
    assert_current(digest, 'unknown', **held.merge(cgroups: 1))
    @manager.empty = true
    { 'job' => '42', 'main_pid' => 123, 'invocation_id' => '2' * 32,
      'control_group' => '/system.slice/foreign.service' }.each do |property, other|
      saved = @manager.state.fetch(property)
      @manager.state[property] = other
      assert_current(digest, 'unknown', **held)
      @manager.state[property] = saved
    end
    assert_current(digest, 'stopped', reads: 1, observations: 1, cgroups: 1)
    @manager.state.merge!('invocation_id' => INVOCATION, 'control_group' => GROUP, 'active_state' => 'failed')
    assert_current(digest, 'stopped', reads: 1, observations: 1, cgroups: 1)
    refute JSON.parse(File.read(host_file('requests.json'))).dig('requests', REQUEST).key?('drained')

    @manager.terminal
    @manager.state['boot_id'] = INSTANCE
    assert_current(digest, 'unknown', **held)
    @manager.state['boot_id'] = BOOT
    assert_equal 'stopped', operate('stop', digest, boot: BOOT, invocation: INVOCATION).fetch('outcome')
    @manager.running
    assert_current(digest, 'unknown', **held)
    @manager.terminal
    @manager.empty = true
    @manager.state['boot_id'] = INSTANCE
    @manager.state['invocation_id'] = INVOCATION
    assert_current(digest, 'unknown', **held)
    @manager.state['invocation_id'] = nil
    assert_current(digest, 'stopped', reads: 1, observations: 1, cgroups: 1)
    @manager.empty = false
    assert_current(digest, 'unknown', **held.merge(cgroups: 1))
  end

  def test_inspect_current_holds_while_the_original_invocation_is_unrecorded
    digest = publish
    assert_equal 'unknown', operate('start', digest).fetch('outcome')
    @manager.running
    assert_equal 'running', operate('inspect', digest).fetch('outcome')
    assert_current(digest, 'rejected', reads: 1, observations: 0, cgroups: 0, error: 'stale_inspection_reference')
    assert_equal 'running', operate('start', digest).fetch('outcome')
    assert_current(digest, 'running', reads: 1, observations: 1, cgroups: 0)
  end

  def test_inspect_current_does_not_create_absent_host_state
    result = operate('inspect-current', publish, boot: BOOT, invocation: INVOCATION)
    assert_equal ['rejected', 'unknown_request'], result.values_at('outcome', 'error_code')
    refute_path_exists File.join(@host_storage, INSTANCE)
    assert_equal [0, 0, [], []], [@manager.observations, @manager.cgroup_checks, @manager.starts, @manager.stops]
  end

  def test_cold_successor_preserves_the_original_intent_without_a_drain
    digest = publish
    @manager.on_start = -> { @manager.running }
    assert_equal 'running', operate('start', digest).fetch('outcome')
    original = File.binread(host_file('requests.json'))
    old = { boot: BOOT, invocation: INVOCATION }
    @manager.terminal
    @manager.empty = true
    assert_equal 'unknown', operate('inspect-cold', digest, **old).fetch('outcome')
    @manager.state['boot_id'] = COLD_BOOT
    assert_equal 'unknown', operate('inspect-current', digest, **old).fetch('outcome')
    next_digest = publish(NEXT_REQUEST, replaces_request_id: REQUEST)
    assert_equal 'rejected', operate('start', next_digest, NEXT_REQUEST).fetch('outcome')
    observation = operate('inspect-cold', digest, **old)
    assert_equal ['cold', BOOT, INVOCATION, GROUP, COLD_BOOT],
                 observation.values_at('outcome', 'boot_id', 'invocation_id', 'control_group', 'current_boot_id')
    assert_equal original, File.binread(host_file('requests.json'))
    assert_equal digest, Digest::SHA256.file(host_file('launch.json')).hexdigest

    @manager.on_start = lambda do
      ledger = JSON.parse(File.read(host_file('requests.json')))
      assert_equal NEXT_REQUEST, ledger.fetch('current')
      assert_equal JSON.parse(original).dig('requests', REQUEST), ledger.dig('requests', REQUEST)
      assert_equal next_digest, Digest::SHA256.file(host_file('launch.json')).hexdigest
      raise Host::Unavailable, 'manager_unavailable'
    end
    cold = old.merge(request: REQUEST, digest: digest, current_boot: COLD_BOOT)
    assert_equal 'unknown', operate('start-cold', next_digest, NEXT_REQUEST, cold:).fetch('outcome')
    @manager.running('2' * 32)
    assert_equal 'running', operate('inspect', next_digest, NEXT_REQUEST).fetch('outcome')
    assert_equal 'rejected', operate('inspect-cold', digest, **old).fetch('outcome')
    assert_equal 'request_already_issued', operate('start-cold', next_digest, NEXT_REQUEST, cold:).fetch('error_code')
    @manager.state['boot_id'] = INSTANCE
    @manager.terminal
    @manager.empty = true
    assert_equal 'request_already_issued', operate('start-cold', next_digest, NEXT_REQUEST, cold:).fetch('error_code')
    assert_equal [UNIT, UNIT], @manager.starts
    assert_empty @manager.stops
  end

  def test_cold_checks_repeated_evidence_before_issue
    digest = publish
    @manager.on_start = -> { @manager.running }
    operate('start', digest)
    @manager.terminal
    @manager.empty = true
    @manager.state['boot_id'] = COLD_BOOT
    old = { boot: BOOT, invocation: INVOCATION }
    cold = old.merge(request: REQUEST, digest: digest, current_boot: COLD_BOOT)
    assert_equal 'cold', operate('inspect-cold', digest, **old).fetch('outcome')
    assert_equal 'request_digest_mismatch', operate('inspect-cold', 'f' * 64, **old).fetch('error_code')
    original = File.binread(host_file('requests.json'))
    next_digest = publish(NEXT_REQUEST, replaces_request_id: REQUEST)
    { boot: INSTANCE, invocation: '2' * 32, digest: 'f' * 64, request: INSTANCE, current_boot: INSTANCE }.each do |key, value|
      result = operate('start-cold', next_digest, NEXT_REQUEST, cold: cold.merge(key => value))
      assert_includes %w[unknown rejected], result.fetch('outcome'), key.to_s
    end
    { 'job' => '42', 'main_pid' => 123, 'invocation_id' => '2' * 32, 'boot_id' => INSTANCE,
      'active_state' => 'active', 'control_group' => '/system.slice/foreign.service' }.each do |key, value|
      before = @manager.state.fetch(key)
      @manager.state[key] = value
      assert_equal 'unknown', operate('start-cold', next_digest, NEXT_REQUEST, cold:).fetch('outcome'), key.to_s
      @manager.state[key] = before
    end
    @manager.empty = false
    assert_equal 'unknown', operate('start-cold', next_digest, NEXT_REQUEST, cold:).fetch('outcome')
    @manager.empty = true
    changed = publish(NEXT_REQUEST, replaces_request_id: REQUEST, binding_revision: 2)
    assert_equal 'cold_predecessor_mismatch', operate('start-cold', changed, NEXT_REQUEST, cold:).fetch('error_code')
    other_app = File.join(@store_root, "#{'b' * 32}-fixture")
    FileUtils.cp_r(@package, other_app)
    package_link = File.join(@instance, 'requests', NEXT_REQUEST, 'package-root')
    File.unlink(package_link)
    File.symlink(other_app, package_link)
    changed = publish(NEXT_REQUEST, replaces_request_id: REQUEST, app_store_path: other_app)
    assert_equal 'cold_predecessor_mismatch', operate('start-cold', changed, NEXT_REQUEST, cold:).fetch('error_code')
    assert_equal original, File.binread(host_file('requests.json'))
    assert_equal digest, Digest::SHA256.file(host_file('launch.json')).hexdigest
    assert_equal [UNIT], @manager.starts
  end

  def test_update_requires_qualified_target_and_durable_drain_and_issues_once
    target = File.join(@store_root, "#{'b' * 32}-update")
    FileUtils.cp_r(@package, target)
    incumbent = File.join(@package, 'bin/workspace-snajpagent-host')
    policy = { 'schema' => 1, 'workspace' => @root, 'target' => target, 'sources' => [@package], 'incumbent_helper' => incumbent }
    qualification = { 'schema' => 2, 'sources' => [@package],
                      'reader' => File.join(@store_root, "#{'c' * 32}-reader/bin/snajpagent") }
    marker = File.join(target, 'share/dev-workspace/snajpagent-update.json')
    File.write(marker, JSON.generate(qualification))

    digest = publish
    target_digest = publish(NEXT_REQUEST, replaces_request_id: REQUEST, app_store_path: target)
    target_root = File.join(@instance, 'requests', NEXT_REQUEST, 'package-root')
    File.unlink(target_root)
    File.symlink(target, target_root)
    old = { boot: BOOT, invocation: INVOCATION }
    update = old.merge(request: REQUEST, digest: digest)
    @manager.on_start = -> { @manager.running }
    assert_equal 'running', operate('start', digest).fetch('outcome')
    unqualified = @controller
    authority_path = File.join(@root, 'snajpagent-new.json')
    authority = { 'schema' => 3, 'gateway_turns' => 'write', 'workspace_root' => @root,
                  'host_helper' => incumbent, 'owner_uid' => Process.uid, 'state_root' => @owner_storage }
    File.write(authority_path, JSON.generate(authority), perm: 0o644)
    config = { 'owner_uid' => Process.uid, 'state_root' => @owner_storage, 'update_policy' => policy }
    @controller = Host::Controller.new(owner_uid: Process.uid, state_root: @owner_storage, host_state: @host_storage,
                                       manager: @manager, receipt_uid: Process.uid, store_root: @store_root,
                                       update_policy: policy,
                                       check_update_authority: -> { Host.current_update_authority?(config, path: authority_path, uid: Process.uid) })
    assert_equal 'update_predecessor_mismatch',
                 operate('start-update', target_digest, NEXT_REQUEST, update:).fetch('error_code')
    running = @manager.state.dup
    @manager.terminal
    @manager.empty = true
    @manager.state['boot_id'] = COLD_BOOT
    assert_equal 'update_predecessor_mismatch',
                 operate('start-update', target_digest, NEXT_REQUEST, update:).fetch('error_code')
    @manager.state = running
    @manager.empty = false
    @manager.on_stop = lambda do
      @manager.terminal
      @manager.empty = true
    end
    assert_equal 'stopped', operate('stop', digest, **old).fetch('outcome')
    drained = File.binread(host_file('requests.json'))
    assert_equal 'update_pair_unqualified',
                 unqualified.call('start-update', INSTANCE, NEXT_REQUEST, target_digest, update:).fetch('error_code')
    assert_equal 'predecessor_not_drained_or_mismatched', operate('start', target_digest, NEXT_REQUEST).fetch('error_code')
    assert_equal 'cold_predecessor_mismatch',
                 operate('start-cold', target_digest, NEXT_REQUEST, cold: update.merge(current_boot: COLD_BOOT)).fetch('error_code')
    @manager.empty = false
    assert_equal 'update_instance_unproved', operate('start-update', target_digest, NEXT_REQUEST, update:).fetch('error_code')
    @manager.empty = true
    @manager.state['boot_id'] = COLD_BOOT
    assert_equal 'stopped', operate('inspect-current', digest, **old).fetch('outcome')
    assert_equal 'update_predecessor_mismatch',
                 operate('start-update', target_digest, NEXT_REQUEST, update: update.merge(digest: 'f' * 64)).fetch('error_code')
    policy['target'] = @package
    assert_equal 'update_pair_unqualified', operate('start-update', target_digest, NEXT_REQUEST, update:).fetch('error_code')
    policy['target'] = target
    source_root = File.join(@instance, 'requests', REQUEST, 'package-root')
    File.unlink(source_root)
    File.symlink(target, source_root)
    assert_equal 'package_root_mismatch', operate('start-update', target_digest, NEXT_REQUEST, update:).fetch('error_code')
    File.unlink(source_root)
    File.symlink(@package, source_root)
    File.write(marker, JSON.generate(qualification.merge('schema' => 1)))
    assert_equal 'update_pair_unqualified', operate('start-update', target_digest, NEXT_REQUEST, update:).fetch('error_code')
    error = assert_raises(Host::Invalid) { Host.require_update_marker!(policy, store_root: @store_root, uid: Process.uid) }
    assert_equal 'update_pair_unqualified', error.message
    File.write(marker, JSON.generate(qualification.merge('sources' => [target])))
    assert_equal 'update_pair_unqualified', operate('start-update', target_digest, NEXT_REQUEST, update:).fetch('error_code')
    File.write(marker, JSON.generate(qualification.merge('reader' => File.join(target, 'bin/snajpagent'))))
    assert_equal 'update_pair_unqualified', operate('start-update', target_digest, NEXT_REQUEST, update:).fetch('error_code')
    multi = [@package, File.join(@store_root, "#{'d' * 32}-extra-source")]
    File.write(marker, JSON.generate(qualification.merge('sources' => multi)))
    error = assert_raises(Host::Invalid) do
      Host.require_update_marker!(policy.merge('sources' => multi), store_root: @store_root, uid: Process.uid)
    end
    assert_equal 'update_pair_unqualified', error.message
    current = qualification.merge('schema' => 3, 'sources' => multi,
                                  'primary' => File.join(@store_root, "#{'e' * 32}-primary"))
    File.write(marker, JSON.generate(current))
    Host.require_update_marker!(policy.merge('sources' => multi), store_root: @store_root, uid: Process.uid)
    assert_raises(Host::Invalid) do
      Host.require_update_marker!(policy.merge('sources' => multi.reverse), store_root: @store_root, uid: Process.uid)
    end
    [@package, target, current['reader'].delete_suffix('/bin/snajpagent')].each do |other|
      File.write(marker, JSON.generate(current.merge('primary' => other)))
      assert_raises(Host::Invalid) do
        Host.require_update_marker!(policy.merge('sources' => multi), store_root: @store_root, uid: Process.uid)
      end
    end
    File.write(marker, JSON.generate(qualification))
    Host.require_update_marker!(policy, store_root: @store_root, uid: Process.uid)
    File.write(authority_path, JSON.generate(authority.merge('host_helper' => target)))
    assert_equal 'update_authority_changed', operate('start-update', target_digest, NEXT_REQUEST, update:).fetch('error_code')
    File.write(authority_path, JSON.generate(authority))
    assert_equal drained, File.binread(host_file('requests.json'))
    assert_equal [UNIT], @manager.starts
    repair = update.merge(repair: true)
    assert_equal 'update_snapshot_unproved',
                 operate('start-update', target_digest, NEXT_REQUEST, update: repair).fetch('error_code')
    assert_equal drained, File.binread(host_file('requests.json'))

    # Fail the actual ledger rename after the new credential is durable.
    fail_ledger_rename do
      result = operate('start-update', target_digest, NEXT_REQUEST, update:)
      assert_equal ['unknown', 'host_state_unavailable'], result.values_at('outcome', 'error_code')
    end
    assert_equal drained, File.binread(host_file('requests.json'))
    assert_equal target_digest, Digest::SHA256.file(host_file('launch.json')).hexdigest
    assert_equal ['rejected', 'unknown_request'],
                 operate('inspect', target_digest, NEXT_REQUEST).values_at('outcome', 'error_code')
    assert_equal 'update_launch_mismatch', operate('start-update', target_digest, NEXT_REQUEST, update:).fetch('error_code')
    snapshot_path = host_file('launch.json')
    snapshot = File.binread(snapshot_path)
    File.binwrite(snapshot_path, snapshot + "\n")
    assert_equal 'update_snapshot_unproved',
                 operate('start-update', target_digest, NEXT_REQUEST, update: repair).fetch('error_code')
    File.rename(snapshot_path, host_file('saved-snapshot'))
    assert_equal 'update_snapshot_unproved',
                 operate('start-update', target_digest, NEXT_REQUEST, update: repair).fetch('error_code')
    File.rename(host_file('saved-snapshot'), snapshot_path)
    File.binwrite(snapshot_path, snapshot)
    source_path = File.join(@instance, 'requests', REQUEST, 'launch.json')
    source_bytes = File.binread(source_path)
    File.binwrite(source_path, source_bytes + "\n")
    assert_equal 'update_launch_mismatch',
                 operate('start-update', target_digest, NEXT_REQUEST, update: repair).fetch('error_code')
    File.binwrite(source_path, source_bytes)
    @manager.empty = false
    assert_equal 'update_instance_unproved',
                 operate('start-update', target_digest, NEXT_REQUEST, update: repair).fetch('error_code')
    @manager.empty = true
    assert_equal drained, File.binread(host_file('requests.json'))
    assert_equal [UNIT], @manager.starts
    assert_equal [UNIT], @manager.stops
    unchanged_snapshot = File.stat(host_file('launch.json')).ino
    @manager.on_start = lambda do
      ledger = JSON.parse(File.binread(host_file('requests.json')))
      assert_equal NEXT_REQUEST, ledger.fetch('current')
      assert_equal JSON.parse(drained).dig('requests', REQUEST), ledger.dig('requests', REQUEST)
      assert_equal target_digest, Digest::SHA256.file(host_file('launch.json')).hexdigest
      assert_equal unchanged_snapshot, File.stat(host_file('launch.json')).ino
      raise Host::Unavailable, 'manager_unavailable'
    end
    assert_equal 'unknown', operate('start-update', target_digest, NEXT_REQUEST, update: repair).fetch('outcome')
    @manager.running('2' * 32)
    assert_equal 'running', operate('inspect', target_digest, NEXT_REQUEST).fetch('outcome')
    assert_equal 'request_already_issued', operate('start-update', target_digest, NEXT_REQUEST, update:).fetch('error_code')
    assert_equal 'request_already_issued', operate('start-update', target_digest, NEXT_REQUEST, update: repair).fetch('error_code')
    assert_equal [UNIT, UNIT], @manager.starts
    assert_equal [UNIT], @manager.stops
    assert_equal authority, JSON.parse(File.read(authority_path))
  end

  def test_update_repair_holds_when_the_successor_ledger_rename_may_have_committed
    target = File.join(@store_root, "#{'b' * 32}-update")
    FileUtils.cp_r(@package, target)
    policy = { 'schema' => 1, 'workspace' => @root, 'target' => target, 'sources' => [@package],
               'incumbent_helper' => File.join(@package, 'bin/workspace-snajpagent-host') }
    marker = { 'schema' => 2, 'sources' => [@package], 'reader' => File.join(@store_root, "#{'c' * 32}-reader/bin/snajpagent") }
    File.write(File.join(target, 'share/dev-workspace/snajpagent-update.json'), JSON.generate(marker))
    digest = publish
    target_digest = publish(NEXT_REQUEST, replaces_request_id: REQUEST, app_store_path: target)
    root = File.join(@instance, 'requests', NEXT_REQUEST, 'package-root')
    File.unlink(root)
    File.symlink(target, root)

    @manager.on_start = -> { @manager.running }
    assert_equal 'running', operate('start', digest).fetch('outcome')
    @manager.on_stop = -> { @manager.terminal; @manager.empty = true }
    old = { boot: BOOT, invocation: INVOCATION }
    assert_equal 'stopped', operate('stop', digest, **old).fetch('outcome')
    @controller = Host::Controller.new(owner_uid: Process.uid, state_root: @owner_storage,
                                       host_state: @host_storage, manager: @manager, receipt_uid: Process.uid,
                                       store_root: @store_root, update_policy: policy, check_update_authority: -> { true })
    update = old.merge(request: REQUEST, digest: digest)
    fail_ledger_rename(after: true) do
      result = operate('start-update', target_digest, NEXT_REQUEST, update:)
      assert_equal ['unknown', 'host_state_unavailable'], result.values_at('outcome', 'error_code')
    end
    assert_equal NEXT_REQUEST, JSON.parse(File.binread(host_file('requests.json'))).fetch('current')
    assert_equal 'unknown', operate('inspect', target_digest, NEXT_REQUEST).fetch('outcome')
    assert_equal 'request_already_issued',
                 operate('start-update', target_digest, NEXT_REQUEST, update: update.merge(repair: true)).fetch('error_code')
    assert_equal [UNIT], @manager.starts
    assert_equal [UNIT], @manager.stops
  end

  def test_cold_starting_only_ledger_proves_only_the_prior_request
    digest = publish
    @manager.on_start = -> { @manager.state.merge!('active_state' => 'activating', 'job' => '42') }
    assert_equal 'starting', operate('start', digest).fetch('outcome')
    @manager.running
    assert_equal 'running', operate('inspect', digest).fetch('outcome')
    original = File.binread(host_file('requests.json'))
    @manager.terminal
    @manager.empty = true
    @manager.state['boot_id'] = COLD_BOOT
    old = { boot: BOOT, invocation: INVOCATION }
    result = operate('inspect-cold', digest, **old)
    assert_equal ['cold', BOOT, COLD_BOOT], result.values_at('outcome', 'boot_id', 'current_boot_id')
    refute result.key?('invocation_id')
    refute result.key?('control_group')
    assert_equal original, File.binread(host_file('requests.json'))
    ledger = JSON.parse(original)
    entry = ledger.fetch('requests').fetch(REQUEST)
    entry['invocation_id'] = INVOCATION
    File.write(host_file('requests.json'), JSON.generate(ledger))
    assert_equal 'stale_cold_reference', operate('inspect-cold', digest, **old).fetch('error_code')
    File.write(host_file('requests.json'), original)
    snapshot = File.binread(host_file('launch.json'))
    File.write(host_file('launch.json'), snapshot + " ")
    assert_equal 'cold_launch_mismatch', operate('inspect-cold', digest, **old).fetch('error_code')
    File.write(host_file('launch.json'), snapshot)

    next_digest = publish(NEXT_REQUEST, replaces_request_id: REQUEST)
    cold = old.merge(request: REQUEST, digest: digest, current_boot: COLD_BOOT)
    @manager.on_start = -> { @manager.running('2' * 32) }
    assert_equal 'running', operate('start-cold', next_digest, NEXT_REQUEST, cold:).fetch('outcome')
    assert_equal JSON.parse(original).dig('requests', REQUEST),
                 JSON.parse(File.read(host_file('requests.json'))).dig('requests', REQUEST)
    assert_equal [UNIT, UNIT], @manager.starts
  end

  def test_cold_refuses_a_predecessor_with_a_recorded_drain
    digest = publish
    old = { boot: BOOT, invocation: INVOCATION }
    @manager.on_start = -> { @manager.running }
    @manager.on_stop = lambda do
      @manager.terminal
      @manager.empty = true
    end
    assert_equal 'running', operate('start', digest).fetch('outcome')
    assert_equal 'stopped', operate('stop', digest, **old).fetch('outcome')
    original = File.binread(host_file('requests.json'))
    @manager.state['boot_id'] = COLD_BOOT
    assert_equal 'stopped', operate('inspect-current', digest, **old).fetch('outcome')
    assert_equal 'cold_predecessor_drained', operate('inspect-cold', digest, **old).fetch('error_code')
    successor = publish(NEXT_REQUEST, replaces_request_id: REQUEST)
    cold = old.merge(request: REQUEST, digest: digest, current_boot: COLD_BOOT)
    assert_equal 'cold_predecessor_drained', operate('start-cold', successor, NEXT_REQUEST, cold:).fetch('error_code')
    assert_equal original, File.binread(host_file('requests.json'))
    assert_equal [UNIT], @manager.starts
  end

  def test_cold_refuses_an_interrupted_stop_before_drain
    digest = publish
    old = { boot: BOOT, invocation: INVOCATION }
    @manager.on_start = -> { @manager.running }
    assert_equal 'running', operate('start', digest).fetch('outcome')
    original = JSON.parse(File.binread(host_file('requests.json')))
    at_issue = nil
    @manager.on_stop = lambda do
      at_issue = File.binread(host_file('requests.json'))
      raise Interrupt
    end
    assert_raises(Interrupt) { operate('stop', digest, **old) }
    assert_equal [UNIT], @manager.stops

    @manager.on_start = nil
    @manager.terminal
    @manager.empty = true
    @manager.state['boot_id'] = COLD_BOOT
    successor = publish(NEXT_REQUEST, replaces_request_id: REQUEST)
    cold = old.merge(request: REQUEST, digest: digest, current_boot: COLD_BOOT)
    replies = [operate('inspect-cold', digest, **old),
               operate('start-cold', successor, NEXT_REQUEST, cold:)]
    assert_equal [%w[rejected cold_predecessor_stop_requested]] * 2,
                 replies.map { |reply| reply.values_at('outcome', 'error_code') }
    original.fetch('requests').fetch(REQUEST)['stop_requested'] = true
    assert_equal original, JSON.parse(at_issue)
    assert_equal at_issue, File.binread(host_file('requests.json'))
    assert_equal digest, Digest::SHA256.file(host_file('launch.json')).hexdigest
    assert_equal [UNIT], @manager.starts
  end

  def test_refuses_unsafe_or_inexact_input_before_native_start
    good_digest = publish
    assert_equal 'launch_identity_mismatch', operate('start', 'f' * 64).fetch('error_code')
    File.chmod(0o755, File.join(@instance, 'tmp'))
    assert_equal 'invalid_directory', operate('start', good_digest).fetch('error_code')
    File.chmod(0o700, File.join(@instance, 'tmp'))

    invalid = publish(app_store_path: '/bin')
    assert_equal 'invalid_application_path', operate('start', invalid).fetch('error_code')
    good_digest = publish
    File.write(@marker, JSON.generate(Host::CAPABILITY.merge('supervisor_protocol' => 1.0)))
    assert_equal 'unsupported_application', operate('start', good_digest).fetch('error_code')
    double_field = write_launch(REQUEST, '{"schema":1,"schema":1}')
    assert_equal 'duplicate_field', operate('start', double_field).fetch('error_code')
    assert_empty @manager.starts
    refute_path_exists host_file('requests.json')
  end

  def test_bootstrap_derives_instance_path_and_passes_fixed_args
    skip 'bootstrap rejects root by contract' if Process.uid.zero?

    digest = publish
    credential_dir = File.join(@root, 'credentials')
    Dir.mkdir(credential_dir, 0o700)
    FileUtils.cp(File.join(@instance, 'requests', REQUEST, 'launch.json'), File.join(credential_dir, 'launch.json'))
    config = { 'owner_uid' => Process.uid, 'state_root' => @owner_storage }
    argv = Host.entry_args(config, INSTANCE, credentials: credential_dir, invocation: INVOCATION, owner_home: @root,
                          store_root: @store_root)
    workspace_key = "#{File.basename(@root)}-#{Digest::SHA256.hexdigest(@root)[0, 16]}"
    auth = File.join(@root, '.local/state/dev-workspaces/snajpagent', workspace_key, 'dotdir/auth')
    assert_equal [@entry, 'snajpagent-runtime', 'supervise',
                  '--launch-request', File.join(credential_dir, 'launch.json'),
                  '--instance', INSTANCE, '--request', REQUEST, '--digest', digest, '--instance-dir', @instance,
                  '--auth-dir', auth], argv
    refute_path_exists auth
    assert_raises(Host::Invalid) do
      Host.entry_args(config, INSTANCE, credentials: credential_dir, invocation: '0' * 32, owner_home: @root,
                      store_root: @store_root)
    end
  end

  def test_helper_accepts_only_the_fixed_verbs_and_flags
    flags = ['--instance', INSTANCE, '--request', REQUEST, '--digest', '1' * 64]
    assert_equal 'inspect', Host.arguments(['inspect', *flags]).first
    exact = [*flags, '--boot-id', BOOT, '--invocation-id', INVOCATION]
    %w[stop inspect-current inspect-cold].each do |verb|
      assert_equal [verb, INSTANCE, REQUEST, '1' * 64, { boot: BOOT, invocation: INVOCATION }],
                   Host.arguments([verb, *exact])
      assert_raises(Host::Invalid) { Host.arguments([verb, *exact[0...-1], '0' * 32]) }
      assert_raises(Host::Invalid) { Host.arguments([verb, *exact, '--control-group', GROUP]) }
    end
    cold = [*exact, '--predecessor-request', NEXT_REQUEST, '--predecessor-digest', '2' * 64, '--current-boot-id', COLD_BOOT]
    assert_equal ['start-cold', INSTANCE, REQUEST, '1' * 64,
                  { cold: { request: NEXT_REQUEST, digest: '2' * 64, boot: BOOT, invocation: INVOCATION, current_boot: COLD_BOOT } }],
                 Host.arguments(['start-cold', *cold])
    assert_raises(Host::Invalid) { Host.arguments(['start-cold', *cold[0...-1], BOOT]) }
    assert_equal ['start-update', INSTANCE, REQUEST, '1' * 64,
                  { update: { request: NEXT_REQUEST, digest: '2' * 64, boot: BOOT, invocation: INVOCATION } }],
                 Host.arguments(['start-update', *cold[0...-2]])
    assert_equal ['start-update', INSTANCE, REQUEST, '1' * 64,
                  { update: { request: NEXT_REQUEST, digest: '2' * 64, boot: BOOT, invocation: INVOCATION, repair: true } }],
                 Host.arguments(['start-update', *cold[0...-2], '--repair-snapshot'])
    assert_raises(Host::Invalid) { Host.arguments(['start-update', *cold]) }
    assert_raises(Host::Invalid) { Host.arguments(['start-update', *cold[0...-2], '--repair-snapshot', '--repair-snapshot']) }
    assert_raises(Host::Invalid) { Host.arguments(['start-cold', *cold, '--repair-snapshot']) }
    assert_raises(Host::Invalid) { Host.arguments(['inspect', *flags, '--repair-snapshot']) }
    [%w[restart], %w[stop], %w[inspect-current], %w[inspect-cold], %w[start-cold], %w[start-update], %w[start --help]].each do |prefix|
      assert_raises(Host::Invalid) { Host.arguments(prefix + flags) }
    end
    assert_raises(Host::Invalid) do
      Host.arguments(['start', '--instance', INSTANCE, '--instance', REQUEST, '--digest', '1' * 64])
    end
  end

  def test_manager_uses_exact_unit_and_requires_a_cgroup_observation
    cgroups = File.join(@root, 'cgroup')
    group = cgroups + GROUP
    FileUtils.mkdir_p(group)
    File.write(File.join(cgroups, 'cgroup.controllers'), "cpu pids\n")
    boot_file = File.join(@root, 'boot_id')
    File.write(boot_file, "#{BOOT}\n")
    manager = Host::Manager.new(systemctl: '/not-executed', timeout: '/not-executed',
                                cgroup_root: cgroups, boot_file: boot_file)
    calls = []
    values = {
      Id: UNIT, LoadState: 'loaded', ActiveState: 'active', ControlGroup: GROUP,
      Job: '', InvocationID: INVOCATION, MainPID: 123
    }
    manager.define_singleton_method(:command) do |*args|
      calls << args
      values.map { |key, value| "#{key}=#{value}\n" }.join
    end
    assert_equal 123, manager.observe(UNIT).fetch('main_pid')
    manager.start(UNIT)
    manager.stop(UNIT)
    assert_equal [['--no-block', 'start', '--', UNIT], ['--no-block', 'stop', '--', UNIT]], calls.last(2)
    values[:LoadState] = 'not-found'
    assert_raises(Host::Unavailable) { manager.observe(UNIT) }
    values[:LoadState] = 'loaded'
    values[:ControlGroup] = '/system.slice/unowned.service'
    assert_raises(Host::Unavailable) { manager.observe(UNIT) }
    assert_raises(Host::Unavailable) { manager.empty?(UNIT) }
    child = File.join(group, 'worker')
    Dir.mkdir(child)
    File.write(File.join(group, 'cgroup.procs'), '')
    File.write(File.join(child, 'cgroup.procs'), "123\n")
    File.write(File.join(group, 'cgroup.events'), "populated 1\nfrozen 0\n")
    refute manager.empty?(UNIT)
    File.write(File.join(child, 'cgroup.procs'), '')
    File.write(File.join(group, 'cgroup.events'), "populated 0\nfrozen 0\n")
    assert manager.empty?(UNIT)
    FileUtils.remove_entry(group)
    assert manager.empty?(UNIT)
  end

  def test_host_state_reserves_space_for_the_stop_receipt
    store = Host::HostState.new(root: @host_storage, instance: INSTANCE, uid: Process.uid)
    store.lock(create: true) do
      body = { 'data' => 'x' * (Host::LEDGER_LIMIT - 128) }
      error = assert_raises(Host::Invalid) { store.publish(body, launch: 'snapshot') }
      assert_equal 'host_state_full', error.message
      refute_path_exists host_file('launch.json')
      store.publish(body)
      assert_path_exists host_file('requests.json')
    end
  end
end
