# frozen_string_literal: true

require 'digest'
require 'json'
require 'open3'
require 'pathname'
require 'tempfile'

module WorkspaceSnajpagentHost
  class Invalid < StandardError; end
  class Unavailable < StandardError; end

  UUID = /\A[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}\z/
  DIGEST = /\A[0-9a-f]{64}\z/
  INVOCATION = /\A[0-9a-f]{32}\z/
  SLUG = /\A[0-9]{4}-[0-9]{2}-[0-9]{2}-[a-z0-9][a-z0-9-]*\z/
  REQUEST_LIMIT = 65_536
  LEDGER_LIMIT = 1_048_576
  # The current receipt grows when its invocation, exact cgroup and drain
  # proof become known. Keep space to persist them even in a full ledger.
  OBSERVATION_RESERVE = 512
  REQUIRED_FIELDS = %w[schema workspace slug session_incarnation binding_revision instance_id request_id app_store_path].freeze
  OPTIONAL_FIELDS = %w[replaces_request_id].freeze
  CAPABILITY = {
    'schema' => 1, 'host_launcher_contract' => 1,
    'launch_request_schema' => 1, 'supervisor_protocol' => 1
  }.freeze

  class UniqueObject < Hash
    def []=(key, value)
      raise Invalid, 'duplicate_field' if key?(key)

      super
    end
  end

  def self.read(path, limit, uid: nil)
    File.open(path, File::RDONLY | File::NOFOLLOW | File::NONBLOCK) do |file|
      stat = file.stat
      raise Invalid, 'invalid_input_file' unless stat.file? &&
        (!uid || (stat.uid == uid && (stat.mode & 0o777) == 0o600))

      data = file.read(limit + 1) || ''
      raise Invalid, 'input_too_large' if data.bytesize > limit

      data
    end
  end

  def self.parse(bytes)
    text = bytes.dup.force_encoding(Encoding::UTF_8)
    raise Invalid, 'invalid_utf8' unless text.valid_encoding?

    JSON.parse(text, object_class: UniqueObject, max_nesting: 12, create_additions: false)
  rescue JSON::ParserError
    raise Invalid, 'invalid_json'
  end

  def self.match?(value, pattern)
    value.is_a?(String) && value.bytesize <= 4096 && pattern.match?(value)
  end

  def self.canonical?(path)
    match?(path, %r{\A/[^[:cntrl:]]*\z}) && Pathname.new(path).cleanpath.to_s == path &&
      File.realpath(path) == path
  end

  def self.private_dir!(path, uid)
    stat = File.lstat(path)
    unless stat.directory? && stat.uid == uid && (stat.mode & 0o777) == 0o700 && File.realpath(path) == path
      raise Invalid, 'invalid_directory'
    end
  end

  def self.sync_dir(path)
    File.open(path, File::RDONLY) { |dir| dir.fsync }
  end

  class Request
    attr_reader :body, :digest

    def initialize(bytes, instance, store_root: '/nix/store')
      @body = WorkspaceSnajpagentHost.parse(bytes)
      @digest = Digest::SHA256.hexdigest(bytes)
      @store_root = store_root
      unless body.is_a?(Hash) && (REQUIRED_FIELDS - body.keys).empty? &&
             (body.keys - REQUIRED_FIELDS - OPTIONAL_FIELDS).empty? &&
             body['schema'].is_a?(Integer) && body['schema'] == 1 &&
             body['instance_id'] == instance && WorkspaceSnajpagentHost.canonical?(body['workspace']) &&
             WorkspaceSnajpagentHost.match?(body['slug'], SLUG) &&
             WorkspaceSnajpagentHost.match?(body['session_incarnation'], DIGEST) &&
             WorkspaceSnajpagentHost.match?(body['request_id'], UUID) &&
             body['binding_revision'].is_a?(Integer) && body['binding_revision'].between?(1, 2**64 - 1) &&
             (!body.key?('replaces_request_id') ||
               (WorkspaceSnajpagentHost.match?(body['replaces_request_id'], UUID) &&
                 body['replaces_request_id'] != body['request_id']))
        raise Invalid, 'invalid_launch_request'
      end
      @package = body['app_store_path']
      unless WorkspaceSnajpagentHost.match?(@package, %r{\A#{Regexp.escape(@store_root)}/[a-z0-9]{32}-[^/[:cntrl:]]+\z}) &&
             WorkspaceSnajpagentHost.canonical?(@package) && File.directory?(@package)
        raise Invalid, 'invalid_application_path'
      end
    end

    def binding
      body.values_at('workspace', 'slug', 'session_incarnation', 'binding_revision', 'app_store_path')
    end

    def executable(package_root: nil)
      if package_root && (!File.symlink?(package_root) || File.realpath(package_root) != @package)
        raise Invalid, 'package_root_mismatch'
      end

      marker = File.join(@package, 'share/dev-workspace/snajpagent-runtime.json')
      capability = WorkspaceSnajpagentHost.parse(WorkspaceSnajpagentHost.read(marker, 4096))
      unless capability == CAPABILITY && capability.values.all?(Integer)
        raise Invalid, 'unsupported_application'
      end

      executable = File.join(@package, 'bin/workspace-portal')
      raise Invalid, 'missing_supervisor' unless File.file?(executable) && File.executable?(executable)

      executable
    end
  end

  class HostState
    def initialize(root:, instance:, uid:)
      @root, @uid = root, uid
      @path = File.join(root, instance)
    end

    def lock(create: false, shared: false)
      WorkspaceSnajpagentHost.private_dir!(@root, @uid)
      if create
        begin
          Dir.mkdir(@path, 0o700)
          WorkspaceSnajpagentHost.sync_dir(@root)
        rescue Errno::EEXIST
          # The per-instance file lock serializes writers after creation.
        end
      end
      flags = File::RDWR | File::NOFOLLOW | (create ? File::CREAT : 0)
      begin
        WorkspaceSnajpagentHost.private_dir!(@path, @uid)
        file = File.open(File.join(@path, 'host.lock'), flags, 0o600)
      rescue Errno::ENOENT
        raise Invalid, 'unknown_request' unless create

        raise
      end

      raise Unavailable, 'instance_busy' unless file.flock((shared ? File::LOCK_SH : File::LOCK_EX) | File::LOCK_NB)

      yield
    ensure
      file&.close
    end

    def read
      bytes = WorkspaceSnajpagentHost.read(File.join(@path, 'requests.json'), LEDGER_LIMIT, uid: @uid)
      # Copy parsed maps before updating them. UniqueObject rejects duplicates
      # on input and is deliberately unsuitable for mutating saved state.
      data = WorkspaceSnajpagentHost.parse(bytes)
      unless data.is_a?(Hash) && data['schema'] == 1 && data['requests'].is_a?(Hash) &&
             data['requests'][data['current']].is_a?(Hash)
        raise Invalid, 'invalid_host_state'
      end
      data.to_h.merge('requests' => data['requests'].transform_values(&:to_h))
    rescue Errno::ENOENT
      { 'schema' => 1, 'current' => nil, 'requests' => {} }
    end

    def publish(ledger, launch: nil)
      bytes = JSON.generate(ledger)
      limit = launch ? LEDGER_LIMIT - OBSERVATION_RESERVE : LEDGER_LIMIT
      raise Invalid, 'host_state_full' if bytes.bytesize > limit

      # A new snapshot is only published while idle. If publication stops
      # here, no new systemd start has been requested and the intent can be
      # published again. After the ledger is durable, the ID is never retried.
      write('launch.json', launch) if launch
      write('requests.json', bytes)
    end

    private

    def write(name, bytes)
      Tempfile.create('pending-', @path) do |file|
        file.binmode
        file.write(bytes)
        file.flush
        file.fsync
        File.rename(file.path, File.join(@path, name))
        WorkspaceSnajpagentHost.sync_dir(@path)
      end
    end
  end

  class Manager
    PROPERTIES = %w[Id LoadState ActiveState Job InvocationID ControlGroup MainPID].freeze

    def initialize(systemctl:, timeout:, cgroup_root: '/sys/fs/cgroup', boot_file: '/proc/sys/kernel/random/boot_id')
      @systemctl, @timeout, @cgroup_root, @boot_file = systemctl, timeout, cgroup_root, boot_file
    end

    def command(*args)
      output, _, status = Open3.capture3(
        @timeout, '--kill-after=1s', '5s', @systemctl, '--system', '--no-pager', '--no-ask-password', *args
      )
      raise Unavailable, 'manager_unavailable' unless status.success? && output.bytesize <= 16_384

      output
    rescue SystemCallError
      raise Unavailable, 'manager_unavailable'
    end

    def start(unit)
      command('--no-block', 'start', '--', unit)
    end

    def stop(unit)
      command('--no-block', 'stop', '--', unit)
    end

    def observe(unit)
      fields = command('show', "--property=#{PROPERTIES.join(',')}", '--', unit)
               .lines.to_h { |line| line.chomp.split('=', 2) }
      boot = WorkspaceSnajpagentHost.read(@boot_file, 128).strip
      # procfs identifies boot_id as a regular file. Pin the unit and never
      # follow a cgroup path other than the template's explicit system slice.
      unless PROPERTIES.all? { |key| fields[key].is_a?(String) } && fields['Id'] == unit &&
             fields['LoadState'] == 'loaded' &&
             %w[active inactive failed activating deactivating reloading].include?(fields['ActiveState']) &&
             WorkspaceSnajpagentHost.match?(boot, UUID) &&
             WorkspaceSnajpagentHost.match?(fields['MainPID'], /\A(?:0|[1-9][0-9]{0,9})\z/) &&
             WorkspaceSnajpagentHost.match?(fields['Job'], /\A(?:[1-9][0-9]*)?\z/) &&
             (fields['ControlGroup'].empty? || fields['ControlGroup'] == "/system.slice/#{unit}") &&
             (fields['InvocationID'].empty? || WorkspaceSnajpagentHost.match?(fields['InvocationID'], INVOCATION))
        raise Unavailable, 'invalid_unit_observation'
      end

      invocation = fields['InvocationID']
      invocation = nil if invocation.empty? || invocation == '0' * 32
      {
        'boot_id' => boot,
        'invocation_id' => invocation,
        'main_pid' => Integer(fields['MainPID']),
        'control_group' => fields['ControlGroup'],
        'active_state' => fields['ActiveState'],
        'job' => fields['Job']
      }
    rescue SystemCallError
      raise Unavailable, 'invalid_unit_observation'
    end

    def empty?(unit)
      unless File.file?(File.join(@cgroup_root, 'cgroup.controllers'))
        raise Unavailable, 'cgroup_v2_unavailable'
      end

      group = File.join(@cgroup_root, 'system.slice', unit)
      begin
        File.stat(group)
      rescue Errno::ENOENT
        return true
      end
      events = WorkspaceSnajpagentHost.read(File.join(group, 'cgroup.events'), 4096)
      match = /^populated ([01])$/.match(events)
      raise Unavailable, 'invalid_cgroup_observation' unless match

      match[1] == '0'
    rescue SystemCallError, Invalid
      raise Unavailable, 'invalid_cgroup_observation'
    end
  end

  class Controller
    def initialize(owner_uid:, state_root:, host_state:, manager:, receipt_uid: 0, store_root: '/nix/store')
      @owner_uid, @state_root, @host_state = owner_uid, state_root, host_state
      @manager, @receipt_uid, @store_root = manager, receipt_uid, store_root
    end

    def call(verb, instance, request, digest, boot: nil, invocation: nil)
      response = { 'schema' => 1, 'instance_id' => instance, 'request_id' => request, 'digest' => digest }
      store = HostState.new(root: @host_state, instance: instance, uid: @receipt_uid)
      unit = "workspace-snajpagent-session@#{instance}.service"
      admitted = false
      store.lock(create: verb == 'start', shared: %w[inspect inspect-current].include?(verb)) do
        ledger = store.read
        entry = ledger['requests'][request]
        if entry
          raise Invalid, 'request_digest_mismatch' unless entry['digest'] == digest

          admitted = true
          if verb == 'inspect-current'
            raise Invalid, 'noncurrent_request' unless request == ledger['current']

            return response.merge(inspect_current(unit, entry, boot, invocation))
          end
          return response.merge(handle_existing(verb, ledger, store, unit, request, entry, boot, invocation))
        end
        raise Invalid, 'unknown_request' unless verb == 'start'

        entry, bytes = prepare(instance, request, digest, unit, ledger)
        admitted = true
        store.publish(ledger, launch: bytes)
        begin
          @manager.start(unit)
        rescue Unavailable
          # The manager may have accepted the job before the reply was lost.
        end
        response.merge(observe(entry, unit)).tap { store.publish(ledger) }
      end
    rescue Invalid => error
      response.merge('outcome' => 'rejected', 'error_code' => error.message)
    rescue Unavailable => error
      response.merge('outcome' => 'unknown', 'error_code' => error.message)
    rescue SystemCallError
      response.merge('outcome' => admitted ? 'unknown' : 'rejected', 'error_code' => 'host_state_unavailable')
    end

    private

    def prepare(instance, request, digest, unit, ledger)
      base = File.join(@state_root, 'instances', instance)
      request_dir = File.join(base, 'requests', request)
      [base, File.join(base, 'tmp'), File.join(base, 'var-tmp'), request_dir].each do |path|
        WorkspaceSnajpagentHost.private_dir!(path, @owner_uid)
      end
      bytes = WorkspaceSnajpagentHost.read(File.join(request_dir, 'launch.json'), REQUEST_LIMIT, uid: @owner_uid)
      launch = Request.new(bytes, instance, store_root: @store_root)
      unless launch.digest == digest && launch.body['request_id'] == request
        raise Invalid, 'launch_identity_mismatch'
      end
      launch.executable(package_root: File.join(request_dir, 'package-root'))

      previous = ledger['requests'][ledger['current']]
      if previous
        unless previous['drained'] && launch.body['replaces_request_id'] == ledger['current'] &&
               launch.binding == previous['binding']
          raise Invalid, 'predecessor_not_drained_or_mismatched'
        end
      elsif launch.body.key?('replaces_request_id')
        raise Invalid, 'unknown_predecessor'
      end

      native = @manager.observe(unit)
      unless terminal?(native) && @manager.empty?(unit) &&
             (native['invocation_id'].nil? || native['invocation_id'] == previous&.fetch('invocation_id', nil))
        raise Invalid, 'instance_not_idle'
      end

      entry = { 'digest' => digest, 'binding' => launch.binding, 'boot_id' => native.fetch('boot_id') }
      entry['predecessor_invocation_id'] = previous['invocation_id'] if previous
      ledger['current'] = request
      ledger['requests'][request] = entry
      [entry, bytes]
    end

    def handle_existing(verb, ledger, store, unit, request, entry, boot, invocation)
      if entry['drained']
        ensure_stop_ref!(entry, boot, invocation) if verb == 'stop'
        return observed_result(entry, 'stopped')
      end
      raise Unavailable, 'noncurrent_request' unless request == ledger['current']

      return stop(ledger, store, unit, entry, boot, invocation) if verb == 'stop'

      observe(entry, unit).tap { store.publish(ledger) if verb == 'start' }
    end

    def inspect_current(unit, entry, boot, invocation)
      group = "/system.slice/#{unit}"
      unless entry['boot_id'] == boot && entry['invocation_id'] == invocation &&
             entry['control_group'] == group && entry['predecessor_invocation_id'] != invocation
        raise Invalid, 'stale_inspection_reference'
      end

      native = @manager.observe(unit)
      same_boot = native['boot_id'] == boot
      native_invocation = native['invocation_id']
      native_group = native['control_group']
      if same_boot && !entry['drained'] && native_invocation == invocation && native_group == group &&
         native['active_state'] == 'active' && native['job'].empty? && native['main_pid'].positive?
        return observed_result(entry, 'running').merge('main_pid' => native['main_pid'])
      end

      # On reboot, only a durable drain rules out lost effects on the original boot.
      terminal_identity = same_boot ? native_invocation.nil? || native_invocation == invocation :
        entry['drained'] == true && native_invocation.nil?
      if terminal_identity && (native_group.empty? || native_group == group) &&
         terminal?(native) && @manager.empty?(unit)
        return observed_result(entry, 'stopped')
      end

      raise Unavailable, 'current_invocation_unproved'
    end

    def stop(ledger, store, unit, entry, boot, invocation)
      native = @manager.observe(unit)
      # A positively observed current invocation may have been returned by
      # passive inspect before it was written to host state.
      observe(entry, unit, native: native)
      if entry['boot_id'] != boot || native['boot_id'] != boot ||
         [entry['invocation_id'], native['invocation_id']].compact.any? { |id| id != invocation }
        raise Invalid, 'stale_stop_reference'
      end

      unless entry['drained'] || (entry['invocation_id'] == invocation && native['invocation_id'] == invocation &&
                                 native['control_group'] == entry['control_group'])
        return observed_result(entry, 'unknown')
      end

      store.publish(ledger)
      return observed_result(entry, 'stopped') if entry['drained']
      return observed_result(entry, 'unknown') unless native['job'].empty?

      begin
        @manager.stop(unit)
      rescue Unavailable
        # Resolve against the retained exact cgroup, never by issuing a
        # different stop or by treating a command error as a drain receipt.
      end
      observe(entry, unit).tap { store.publish(ledger) }
    end

    def ensure_stop_ref!(entry, boot, invocation)
      unless entry['boot_id'] == boot && entry['invocation_id'] == invocation
        raise Invalid, 'stale_stop_reference'
      end
    end

    def terminal?(native)
      %w[inactive failed].include?(native['active_state']) && native['job'].empty? && native['main_pid'].zero?
    end

    def observe(entry, unit, native: @manager.observe(unit))
      return observed_result(entry, 'unknown') if entry['boot_id'] != native['boot_id']

      invocation = native['invocation_id']
      if invocation
        if invocation == entry['predecessor_invocation_id'] ||
           (entry['invocation_id'] && invocation != entry['invocation_id'])
          return observed_result(entry, 'unknown')
        end
      end
      if invocation && native['control_group'] == "/system.slice/#{unit}" && native['main_pid'] > 0
        entry['invocation_id'] = invocation
        entry['control_group'] = native['control_group']
        if native['active_state'] == 'active' && native['job'].empty?
          return observed_result(entry, 'running').merge('main_pid' => native['main_pid'])
        end
      end
      if entry['control_group'] && terminal?(native) && @manager.empty?(unit)
        entry['drained'] = true
        return observed_result(entry, 'stopped')
      end
      outcome = native['active_state'] == 'activating' || (!entry['invocation_id'] && !native['job'].empty?) ? 'starting' : 'unknown'
      observed_result(entry, outcome)
    end

    def observed_result(entry, outcome)
      entry.slice('boot_id', 'invocation_id', 'control_group').merge('outcome' => outcome)
    end
  end

  def self.entry_args(config, instance, credentials:, invocation:, owner_home:, uid: Process.uid, store_root: '/nix/store')
    unless uid != 0 && uid == config.fetch('owner_uid') && Process.euid == uid &&
           match?(instance, UUID) && match?(invocation, INVOCATION) && invocation != '0' * 32 &&
           match?(credentials, %r{\A/[^[:cntrl:]]+\z})
      raise Invalid, 'invalid_unit_entry'
    end

    directory = File.join(config.fetch('state_root'), 'instances', instance)
    private_dir!(directory, uid)
    path = File.join(credentials, 'launch.json')
    launch = Request.new(read(path, REQUEST_LIMIT), instance, store_root: store_root)
    workspace = launch.body.fetch('workspace')
    basename = File.basename(workspace)
    unless canonical?(owner_home) && basename != '/'
      raise Invalid, 'invalid_owner_state_root'
    end
    workspace_key = "#{basename}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}"
    auth = File.join(owner_home, '.local/state/dev-workspaces/snajpagent', workspace_key, 'dotdir/auth')
    [launch.executable, 'snajpagent-runtime', 'supervise', '--launch-request', path,
     '--instance', instance, '--request', launch.body.fetch('request_id'), '--digest', launch.digest,
     '--instance-dir', directory, '--auth-dir', auth]
  end

  def self.arguments(argv)
    verb = argv.shift
    required = %w[--instance --request --digest]
    exact = %w[stop inspect-current].include?(verb)
    required += %w[--boot-id --invocation-id] if exact
    unless %w[start inspect inspect-current stop].include?(verb) && argv.length == required.length * 2
      raise Invalid, 'invalid_arguments'
    end

    keys = argv.each_slice(2).map(&:first)
    raise Invalid, 'invalid_arguments' unless keys.sort == required.sort

    flags = argv.each_slice(2).to_h
    instance, request, digest, boot, invocation =
      flags.values_at('--instance', '--request', '--digest', '--boot-id', '--invocation-id')
    unless match?(instance, UUID) && match?(request, UUID) && match?(digest, DIGEST) &&
           (!exact || (match?(boot, UUID) && match?(invocation, INVOCATION) && invocation != '0' * 32))
      raise Invalid, 'invalid_arguments'
    end

    [verb, instance, request, digest, { boot: boot, invocation: invocation }]
  end

  def self.cli(argv)
    path, mode = argv.shift(2)
    config = parse(read(path, 4096))
    if mode == 'entry'
      raise Invalid, 'invalid_unit_entry' unless argv.length == 1

      # The installed wrapper sets HOME to the configured owner home after clearing the environment.
      exec(*entry_args(config, argv.first, credentials: ENV['CREDENTIALS_DIRECTORY'],
                       invocation: ENV['INVOCATION_ID'], owner_home: ENV['HOME']))
    end
    unless mode == 'controller' && Process.euid.zero? &&
           ['', config.fetch('owner_uid').to_s].include?(ENV.fetch('SUDO_UID', ''))
      raise Invalid, 'invalid_controller_identity'
    end

    verb, instance, request, digest, stop_ref = arguments(argv)
    File.umask(0o077)
    controller = Controller.new(
      owner_uid: config.fetch('owner_uid'), state_root: config.fetch('state_root'),
      host_state: config.fetch('host_state'),
      manager: Manager.new(systemctl: config.fetch('systemctl'), timeout: config.fetch('timeout'))
    )
    result = controller.call(verb, instance, request, digest, **stop_ref)
    puts JSON.generate(result)
    result['outcome'] == 'rejected' ? 1 : 0
  rescue Invalid, SystemCallError, KeyError
    if mode == 'entry'
      warn 'snajpagent host bootstrap refused the launch request'
    else
      puts JSON.generate('schema' => 1, 'outcome' => 'rejected', 'error_code' => 'invalid_host_request')
    end
    1
  end
end

exit WorkspaceSnajpagentHost.cli(ARGV) if $PROGRAM_NAME == __FILE__
