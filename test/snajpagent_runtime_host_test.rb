# frozen_string_literal: true

require 'fileutils'
require 'minitest/autorun'
require 'tmpdir'
require_relative '../libexec/workspace-snajpagent-host'

class SnajpagentRuntimeHostTest < Minitest::Test
  Host = WorkspaceSnajpagentHost
  INSTANCE = '11111111-2222-4333-8444-555555555555'
  REQUEST = '11111111-2222-4333-8444-aaaaaaaaaaaa'
  NEXT_REQUEST = '11111111-2222-4333-8444-bbbbbbbbbbbb'
  BOOT = '11111111-2222-4333-8444-cccccccccccc'
  INVOCATION = '1' * 32
  UNIT = "workspace-snajpagent-session@#{INSTANCE}.service"
  GROUP = "/system.slice/#{UNIT}"

  class FakeManager
    attr_reader :starts, :stops
    attr_accessor :state, :empty, :on_start, :on_stop

    def initialize
      @starts, @stops = [], []
      @state = {
        'boot_id' => BOOT, 'active_state' => 'inactive', 'job' => '',
        'invocation_id' => nil, 'main_pid' => 0, 'control_group' => ''
      }
      @empty = true
    end

    def observe(unit)
      raise 'unexpected unit' unless unit == UNIT

      state.dup
    end

    def empty?(unit)
      raise 'unexpected unit' unless unit == UNIT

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
    [%w[restart], %w[stop], %w[start --help]].each do |prefix|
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
    values[:ControlGroup] = '/system.slice/unowned.service'
    assert_raises(Host::Unavailable) { manager.observe(UNIT) }
    assert_raises(Host::Unavailable) { manager.empty?(UNIT) }
    File.write(File.join(group, 'cgroup.events'), "populated 1\nfrozen 0\n")
    refute manager.empty?(UNIT)
    File.write(File.join(group, 'cgroup.events'), "populated 0\nfrozen 0\n")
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
