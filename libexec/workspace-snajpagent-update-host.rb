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

  def self.read(path, limit, uid: nil, authority: false)
    File.open(path, File::RDONLY | File::NOFOLLOW | File::NONBLOCK) do |file|
      stat = file.stat
      mode = authority ? (stat.mode & 0o022).zero? : (stat.mode & 0o777) == 0o600
      raise Invalid, 'invalid_input_file' unless stat.file? && (!uid || (stat.uid == uid && mode))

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

  def self.package_path?(path, store_root)
    match?(path, %r{\A#{Regexp.escape(store_root)}/[a-z0-9]{32}-[^/[:cntrl:]]+\z})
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
      unless WorkspaceSnajpagentHost.package_path?(@package, @store_root) &&
             WorkspaceSnajpagentHost.canonical?(@package) && File.directory?(@package)
        raise Invalid, 'invalid_application_path'
      end
    end

    def session_binding
      body.values_at('workspace', 'slug', 'session_incarnation', 'binding_revision')
    end

    def binding
      [*session_binding, @package]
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

    def launch_snapshot
      WorkspaceSnajpagentHost.read(File.join(@path, 'launch.json'), REQUEST_LIMIT, uid: @uid)
    end

    def publish(ledger, launch: nil, retain_launch: false)
      bytes = JSON.generate(ledger)
      limit = launch ? LEDGER_LIMIT - OBSERVATION_RESERVE : LEDGER_LIMIT
      raise Invalid, 'host_state_full' if bytes.bytesize > limit

      # Start cannot reach systemd before the ledger is durable. Update repair
      # retains the exact snapshot already published by the interrupted call.
      if retain_launch
        WorkspaceSnajpagentHost.sync_dir(@path)
      elsif launch
        write('launch.json', launch)
      end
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
    def initialize(owner_uid:, state_root:, host_state:, manager:, receipt_uid: 0, store_root: '/nix/store', update_policy: nil,
                   check_update_authority: nil)
      @owner_uid, @state_root, @host_state = owner_uid, state_root, host_state
      @manager, @receipt_uid, @store_root = manager, receipt_uid, store_root
      @update_policy = update_policy
      @check_update_authority = check_update_authority
    end

    def call(verb, instance, request, digest, boot: nil, invocation: nil, cold: nil, update: nil)
      response = { 'schema' => 1, 'instance_id' => instance, 'request_id' => request, 'digest' => digest }
      raise Invalid, 'invalid_arguments' unless (verb == 'start-cold') == !cold.nil? && (verb == 'start-update') == !update.nil?

      store = HostState.new(root: @host_state, instance: instance, uid: @receipt_uid)
      unit = "workspace-snajpagent-session@#{instance}.service"
      admitted = false
      store.lock(create: verb == 'start', shared: %w[inspect inspect-current inspect-cold].include?(verb)) do
        ledger = store.read
        entry = ledger['requests'][request]
        if entry
          raise Invalid, 'request_digest_mismatch' unless entry['digest'] == digest

          admitted = true
          raise Invalid, 'request_already_issued' if %w[start-cold start-update].include?(verb)

          if %w[inspect-current inspect-cold].include?(verb)
            raise Invalid, 'noncurrent_request' unless request == ledger['current']

            if verb == 'inspect-cold'
              native = observe_cold(store, instance, unit, request, entry, boot, invocation)
              return response.merge(observed_result(entry, 'cold'), 'current_boot_id' => native.fetch('boot_id'))
            end
            return response.merge(inspect_current(unit, entry, boot, invocation))
          end
          return response.merge(handle_existing(verb, ledger, store, unit, request, entry, boot, invocation))
        end
        raise Invalid, 'unknown_request' unless %w[start start-cold start-update].include?(verb)

        entry, bytes = prepare(instance, request, digest, unit, ledger, store, cold:, update:)
        admitted = true
        store.publish(ledger, launch: bytes, retain_launch: update && update[:repair])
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

    def prepare(instance, request, digest, unit, ledger, store, cold:, update:)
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
      if update
        native = observe_update(store, instance, unit, ledger['current'], previous, launch, bytes, update)
      elsif cold
        unless previous && cold.fetch(:request) == ledger['current'] && cold.fetch(:digest) == previous['digest'] &&
               launch.body['replaces_request_id'] == ledger['current'] && launch.binding == previous['binding']
          raise Invalid, 'cold_predecessor_mismatch'
        end
        native = observe_cold(store, instance, unit, ledger['current'], previous, cold.fetch(:boot),
                              cold.fetch(:invocation), current_boot: cold.fetch(:current_boot))
      elsif previous
        unless previous['drained'] && launch.body['replaces_request_id'] == ledger['current'] &&
               launch.binding == previous['binding']
          raise Invalid, 'predecessor_not_drained_or_mismatched'
        end
      elsif launch.body.key?('replaces_request_id')
        raise Invalid, 'unknown_predecessor'
      end

      unless cold || update
        native = @manager.observe(unit)
        unless terminal?(native) && @manager.empty?(unit) &&
               (native['invocation_id'].nil? || native['invocation_id'] == previous&.fetch('invocation_id', nil))
          raise Invalid, 'instance_not_idle'
        end
      end

      entry = { 'digest' => digest, 'binding' => launch.binding, 'boot_id' => native.fetch('boot_id') }
      entry['predecessor_invocation_id'] = previous['invocation_id'] if previous
      ledger['current'] = request
      ledger['requests'][request] = entry
      [entry, bytes]
    end

    def observe_update(store, instance, unit, current, entry, launch, bytes, update)
      group = "/system.slice/#{unit}"
      unless entry && entry['drained'] == true && current == update.fetch(:request) &&
             entry['digest'] == update.fetch(:digest) && entry['boot_id'] == update.fetch(:boot) &&
             entry['invocation_id'] == update.fetch(:invocation) && entry['control_group'] == group &&
             entry['predecessor_invocation_id'] != entry['invocation_id'] &&
             launch.body['replaces_request_id'] == current
        raise Invalid, 'update_predecessor_mismatch'
      end

      source_dir = File.join(@state_root, 'instances', instance, 'requests', current)
      source_bytes = store.launch_snapshot
      if update[:repair]
        # A matching root snapshot and no successor ledger entry identify the
        # only publication split where the successor could not have started.
        raise Invalid, 'update_snapshot_unproved' unless source_bytes == bytes

        WorkspaceSnajpagentHost.private_dir!(source_dir, @owner_uid)
        source_bytes = WorkspaceSnajpagentHost.read(File.join(source_dir, 'launch.json'), REQUEST_LIMIT, uid: @owner_uid)
      end
      source = Request.new(source_bytes, instance, store_root: @store_root)
      unless source.digest == entry['digest'] && source.binding == entry['binding'] &&
             source.body['request_id'] == current && launch.session_binding == source.session_binding
        raise Invalid, 'update_launch_mismatch'
      end
      source.executable(package_root: File.join(source_dir, 'package-root'))
      admit_update!(source, launch)

      native = @manager.observe(unit)
      invocation = native['invocation_id']
      matched = native['boot_id'] == entry['boot_id'] ? invocation.nil? || invocation == entry['invocation_id'] : invocation.nil?
      unless matched && ['', group].include?(native['control_group']) && terminal?(native) && @manager.empty?(unit)
        raise Unavailable, 'update_instance_unproved'
      end
      raise Invalid, 'update_authority_changed' unless @check_update_authority&.call

      native
    rescue Errno::ENOENT
      raise unless update[:repair]

      raise Invalid, 'update_snapshot_unproved'
    end

    def admit_update!(source, target)
      policy = @update_policy
      old_app = source.body.fetch('app_store_path')
      new_app = target.body.fetch('app_store_path')
      unless policy.is_a?(Hash) && policy['workspace'] == source.body['workspace'] &&
             policy['target'] == new_app && old_app != new_app &&
             policy['sources'].is_a?(Array) && policy['sources'].include?(old_app)
        raise Invalid, 'update_pair_unqualified'
      end
      WorkspaceSnajpagentHost.require_update_marker!(policy, store_root: @store_root, uid: @receipt_uid)
    end

    def observe_cold(store, instance, unit, request, entry, boot, invocation, current_boot: nil)
      raise Invalid, 'cold_predecessor_drained' if entry['drained']
      raise Invalid, 'cold_predecessor_stop_requested' if entry.key?('stop_requested')

      group = "/system.slice/#{unit}"
      # Start can persist intent before systemd has an invocation to record.
      # Saved Ready custody for this case belongs to the managed caller.
      missing_invocation = !entry.key?('invocation_id') && !entry.key?('control_group')
      unless entry['boot_id'] == boot && entry['predecessor_invocation_id'] != invocation &&
             (missing_invocation || (entry['invocation_id'] == invocation && entry['control_group'] == group))
        raise Invalid, 'stale_cold_reference'
      end

      launch = Request.new(store.launch_snapshot, instance, store_root: @store_root)
      unless launch.body['request_id'] == request && launch.digest == entry['digest'] && launch.binding == entry['binding']
        raise Invalid, 'cold_launch_mismatch'
      end

      native = @manager.observe(unit)
      new_boot = native.fetch('boot_id')
      unless new_boot != boot && (!current_boot || current_boot == new_boot) &&
             native['invocation_id'].nil? && ['', group].include?(native['control_group']) &&
             terminal?(native) && @manager.empty?(unit)
        raise Unavailable, 'cold_instance_unproved'
      end
      native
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

      issue_stop = !entry['drained'] && native['job'].empty?
      # Preserve the exact Stop intent if the host goes down before drain.
      entry['stop_requested'] = true if issue_stop
      store.publish(ledger)
      return observed_result(entry, 'stopped') if entry['drained']
      return observed_result(entry, 'unknown') unless issue_stop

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
    repair = verb == 'start-update' && argv.last == '--repair-snapshot'
    argv.pop if repair
    required = %w[--instance --request --digest]
    exact = %w[stop inspect-current inspect-cold start-cold start-update].include?(verb)
    required += %w[--boot-id --invocation-id] if exact
    required += %w[--predecessor-request --predecessor-digest] if %w[start-cold start-update].include?(verb)
    required << '--current-boot-id' if verb == 'start-cold'
    unless %w[start inspect inspect-current inspect-cold start-cold start-update stop].include?(verb) && argv.length == required.length * 2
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

    ref = { boot: boot, invocation: invocation }
    if %w[start-cold start-update].include?(verb)
      previous, previous_digest, current_boot =
        flags.values_at('--predecessor-request', '--predecessor-digest', '--current-boot-id')
      unless match?(previous, UUID) && previous != request && match?(previous_digest, DIGEST) &&
             (verb == 'start-update' || (match?(current_boot, UUID) && current_boot != boot))
        raise Invalid, 'invalid_arguments'
      end
      predecessor = { request: previous, digest: previous_digest, boot: boot, invocation: invocation }
      ref = verb == 'start-cold' ? { cold: predecessor.merge(current_boot: current_boot) } : { update: predecessor }
      predecessor[:repair] = true if repair
    end
    [verb, instance, request, digest, ref]
  end

  def self.require_update_marker!(policy, store_root: '/nix/store', uid: 0)
    unless policy.is_a?(Hash) && policy.keys.sort == %w[incumbent_helper schema sources target workspace] &&
           policy['schema'].is_a?(Integer) && policy['schema'] == 1
      raise Invalid, 'update_pair_unqualified'
    end

    target, sources = policy.values_at('target', 'sources')
    unless package_path?(target, store_root) && sources.is_a?(Array) && sources.length.between?(1, 32) && sources.uniq == sources &&
           sources.all? { |app| app != target && package_path?(app, store_root) }
      raise Invalid, 'update_pair_unqualified'
    end

    marker = parse(read(File.join(target, 'share/dev-workspace/snajpagent-update.json'), 4096, uid:, authority: true))
    reader = marker.is_a?(Hash) && marker['reader']
    qualified = if marker.is_a?(Hash) && marker['schema'].is_a?(Integer) && marker['sources'] == sources
                  case marker['schema']
                  when 2
                    marker.keys.sort == %w[reader schema sources] && sources.length == 1
                  when 3
                    primary = marker['primary']
                    marker.keys.sort == %w[primary reader schema sources] && package_path?(primary, store_root) &&
                      ![target, *sources].include?(primary) && reader != "#{primary}/bin/snajpagent"
                  end
                end
    unless qualified &&
           match?(reader, %r{\A#{Regexp.escape(store_root)}/[a-z0-9]{32}-[^/[:cntrl:]]+/bin/snajpagent\z}) &&
           ![target, *sources].include?(reader.delete_suffix('/bin/snajpagent'))
      raise Invalid, 'update_pair_unqualified'
    end
  rescue Errno::ENOENT
    raise Invalid, 'update_pair_unqualified'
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
    unless %w[controller update-controller].include?(mode) && Process.euid.zero? &&
           ['', config.fetch('owner_uid').to_s].include?(ENV.fetch('SUDO_UID', ''))
      raise Invalid, 'invalid_controller_identity'
    end

    if mode == 'update-controller' && argv == ['start-update']
      raise Invalid, 'update_authority_changed' unless current_update_authority?(config)

      require_update_marker!(config.fetch('update_policy'))
      puts JSON.generate('schema' => 2, 'outcome' => 'update_ready')
      return 0
    end

    verb, instance, request, digest, stop_ref = arguments(argv)
    update = verb == 'start-update'
    raise Invalid, 'invalid_arguments' unless update == (mode == 'update-controller')

    File.umask(0o077)
    controller = Controller.new(
      owner_uid: config.fetch('owner_uid'), state_root: config.fetch('state_root'),
      host_state: config.fetch('host_state'),
      manager: Manager.new(systemctl: config.fetch('systemctl'), timeout: config.fetch('timeout')),
      update_policy: update ? config.fetch('update_policy') : nil,
      check_update_authority: update ? -> { current_update_authority?(config) } : nil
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

  def self.current_update_authority?(config, path: '/etc/dev-workspaces/snajpagent-new.json', uid: 0)
    current = parse(read(path, 16_384, uid:, authority: true))
    policy = config.fetch('update_policy')
    current.is_a?(Hash) && current['schema'].is_a?(Integer) && current['schema'] == 3 &&
      current['gateway_turns'] == 'write' && current['workspace_root'] == policy.fetch('workspace') &&
      current['host_helper'] == policy.fetch('incumbent_helper') && current['owner_uid'] == config.fetch('owner_uid') &&
      current['state_root'] == config.fetch('state_root')
  rescue Invalid, SystemCallError, KeyError
    false
  end
end

exit WorkspaceSnajpagentHost.cli(ARGV) if $PROGRAM_NAME == __FILE__
