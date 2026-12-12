# frozen_string_literal: true

require 'json'
require 'open3'
require 'securerandom'

module DevWorkspaceHost
  # The Go controller alone interprets and writes private maintenance state.
  # Ruby retains the existing profile/systemd/claim ownership and lock ordering.
  module WorkspaceMaintenanceHost
    MAINTENANCE_DIAGNOSTIC_LIMIT = 16 * 1024
    MAINTENANCE_DELIVERY_STAGES = %w[
      rpc:initialize rpc:project/read rpc:thread/read rpc:thread/turns/list
      rpc:thread/items/list rpc:thread/list rpc:thread/loaded/list rpc:thread/queue/list
      writer-lock writer-acquisition transmission submission-lock legacy-ledger-load
      submission-write submission-transaction send admission
    ].freeze

    MAINTENANCE_MONITOR_STAGES = %w[
      inventory-store owner-identity owner-match receipt-proof native-project
      native-thread native-bootstrap native-archive-state native-idle unknown
    ].freeze
    MAINTENANCE_ARCHIVE_SUBSTEPS = %w[
      identity home metadata-initial metadata-identity rollout-path active-file
      metadata-active-recheck active-file-recheck archive-directory archive-file
      archive-open archive-header archive-header-identity cancel-check
      archive-file-recheck metadata-archive-recheck metadata-equality archive-final-file unknown
    ].freeze

    # Complete fixed format only: no identity strings, optional tails or raw
    # errors. Older maintenance_monitor lines retain their parser unchanged.
    MAINTENANCE_BUDGET_COUNTERS = %w[process invocation owner prefix_count slowest_ordinal first_proof_ordinal total_count].freeze
    MAINTENANCE_BUDGET_TIMES = %w[
      owner_elapsed_ms owner_remaining_ms proof_elapsed_ms proof_entry_remaining_ms proof_exit_remaining_ms
      store_list_ms operation_projection_ms observer_list_ms observer_projection_ms owner_checks_ms
      utility_loop_ms observer_recheck_ms observer_checks_ms prefix_elapsed_ms slowest_elapsed_ms
      total_elapsed_ms first_block_offset_ms tail_elapsed_ms
    ].freeze
    MAINTENANCE_BUDGET_KEYS = (%w[process invocation owner selected_first stage cause substep] +
                             MAINTENANCE_BUDGET_TIMES.first(5) + MAINTENANCE_BUDGET_TIMES[5, 8] +
                             %w[prefix_count prefix_elapsed_ms slowest_ordinal slowest_elapsed_ms first_proof_ordinal
                                total_count total_elapsed_ms first_block_offset_ms tail_elapsed_ms]).freeze

    private

    # Keep only fixed delivery/proof fields, never raw stderr or cause text.
    # The source owner may be forwarded through an unselected candidate process.
    def maintenance_budget_diagnostic(line)
      return nil if line.bytesize > 2048
      body = line.sub(/\A(?:[0-9]{4}\/[0-9]{2}\/[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} )?maintenance_monitor_budget /n, '').chomp
      pairs = body.split(' ').map { |field| field.split('=', -1) }
      return nil unless pairs.all? { |pair| pair.length == 2 } && pairs.map(&:first) == MAINTENANCE_BUDGET_KEYS
      return nil unless body == pairs.map { |key, value| "#{key}=#{value}" }.join(' ')
      fields = pairs.to_h
      return nil unless MAINTENANCE_MONITOR_STAGES.include?(fields['stage']) &&
                        %w[deadline cancelled proof-refused unknown].include?(fields['cause']) &&
                        MAINTENANCE_ARCHIVE_SUBSTEPS.include?(fields['substep']) &&
                        %w[true false].include?(fields['selected_first'])
      return nil unless (MAINTENANCE_BUDGET_COUNTERS + MAINTENANCE_BUDGET_TIMES).all? do |key|
        value = fields[key]
        limit = MAINTENANCE_BUDGET_COUNTERS.include?(key) ? 999_999_999 : 600_000
        value.match?(/\A(?:-1|0|[1-9][0-9]{0,8})\z/n) && value.to_i <= limit
      end
      "maintenance_monitor_budget #{body}\n"
    end

    def maintenance_control_diagnostics(errors)
      prefix = errors.read(MAINTENANCE_DIAGNOSTIC_LIMIT + 1).to_s.b
      truncated = prefix.bytesize > MAINTENANCE_DIAGNOSTIC_LIMIT
      prefix = prefix.byteslice(0, MAINTENANCE_DIAGNOSTIC_LIMIT)
      while errors.read(4096)
        truncated = true
      end
      summary = +''
      prefix.each_line do |line|
        next unless line.end_with?("\n")
        if line.match?(/\A(?:[0-9]{4}\/[0-9]{2}\/[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} )?maintenance_monitor_budget /n)
          safe = maintenance_budget_diagnostic(line)
          next unless safe
          if summary.bytesize + safe.bytesize > MAINTENANCE_DIAGNOSTIC_LIMIT
            truncated = true
            break
          end
          summary << safe
          next
        end
        monitor = /\A(?:[0-9]{4}\/[0-9]{2}\/[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} )?maintenance_monitor stage=(\S+) cause=(\S+) substep=(\S+) owner_elapsed_ms=(-1|[0-9]{1,6}) owner_remaining_ms=(-1|[0-9]{1,6}) proof_elapsed_ms=(-1|[0-9]{1,6}) proof_entry_remaining_ms=(-1|[0-9]{1,6}) proof_exit_remaining_ms=(-1|[0-9]{1,6})\n\z/n.match(line)
        if monitor
          stage, cause, substep, *times = monitor.captures
          next unless MAINTENANCE_MONITOR_STAGES.include?(stage) && %w[deadline cancelled proof-refused unknown].include?(cause) &&
                      MAINTENANCE_ARCHIVE_SUBSTEPS.include?(substep) && times.all? { |value| value.to_i <= 600_000 }
          safe = "maintenance_monitor stage=#{stage} cause=#{cause} substep=#{substep} " \
                 "owner_elapsed_ms=#{times[0]} owner_remaining_ms=#{times[1]} proof_elapsed_ms=#{times[2]} " \
                 "proof_entry_remaining_ms=#{times[3]} proof_exit_remaining_ms=#{times[4]}\n"
          if summary.bytesize + safe.bytesize > MAINTENANCE_DIAGNOSTIC_LIMIT
            truncated = true
            break
          end
          summary << safe
          next
        end
        fields = /\A(?:[0-9]{4}\/[0-9]{2}\/[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} )?delivery stage=(\S+) thread=([^ ]*) attempt=([^ ]*) duration=(\S+) failed=(true|false)\n\z/n.match(line)
        next unless fields && MAINTENANCE_DELIVERY_STAGES.include?(fields[1])
        stage, thread, attempt, duration, failed = fields.captures
        next unless duration.bytesize <= 64 && duration.match?(/\A(?:[0-9]+(?:\.[0-9]+)?(?:ns|us|ms|s|m|h|\xC2\xB5s))+\z/n)
        thread, attempt = [thread, attempt].map do |identity|
          identity.match?(/\A[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\z/n) ? identity : 'unknown'
        end
        safe = "delivery stage=#{stage} thread=#{thread} attempt=#{attempt} duration=#{duration} failed=#{failed}\n"
        if summary.bytesize + safe.bytesize > MAINTENANCE_DIAGNOSTIC_LIMIT
          truncated = true
          break
        end
        summary << safe
      end
      return '' if summary.empty? && !truncated

      "maintenance control diagnostics truncated=#{truncated}\n#{summary}"
    end

    def maintenance_control(request, worker: true, workspace: nil)
      environment, workspace = maintenance_control_environment(request, workspace)

      command = [File.join(package_root, 'bin/workspace-portal'), 'maintenance-control',
                 '--user-state-root', @state, '--host-profile', @profile, '--workspace', workspace]
      command << '--worker' if worker
      command.concat(['--repair-cancellation-source', @maintenance_cancel_repair]) if @maintenance_cancel_repair
      output = nil
      status = nil
      diagnostics = ''
      Open3.popen3(environment, *command) do |input, result, errors, waiter|
        diagnostic = Thread.new { maintenance_control_diagnostics(errors) }
        input.write(JSON.generate(request.merge('schema' => 1, 'invocation' => @env.fetch('INVOCATION_ID', ''))))
        input.close
        output = result.read(4 * 1024 * 1024 + 1) || ''
        status = waiter.value
        diagnostics = diagnostic.value
      end
      raise Error, 'maintenance control failed; retain its journal for recovery' unless status.success?
      raise Error, 'maintenance control response exceeds bounds' if output.bytesize > 4 * 1024 * 1024

      response = JSON.parse(output)
      unless response['schema'] == 1 && response['status'].is_a?(String)
        raise Error, 'maintenance control returned an invalid response'
      end
      if response['status'] == 'refused'
        action = request['action']
        action = 'unknown' unless action.is_a?(String) && action.match?(/\A[a-z][a-z0-9-]{0,63}\z/)
        operation = request['operationId']
        operation = 'unknown' unless operation.is_a?(String) && operation.match?(/\A[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\z/)
        raise Error, "maintenance control refused: #{response.fetch('reason', 'unknown')} (action=#{action} operation=#{operation})"
      end

      response
    rescue Error, JSON::ParserError
      @err.print(diagnostics) if diagnostics && !diagnostics.empty?
      raise
    end

    # This projection only selects the child environment. The controller still
    # validates the complete retained journal before any proof or effect.
    def maintenance_control_environment(request, workspace)
      read_only = %w[active status inspect startup-status].include?(request['action'])
      operation = request['operation']
      raise Error, 'invalid maintenance authority' if operation && !operation.is_a?(Hash)
      identity = request['operationId']
      if !identity && %w[active status].include?(request['action'])
        pointer = File.join(@state, 'maintenance', 'active.json')
        if File.file?(pointer)
          pointer_bytes = File.binread(pointer, 4097)
          raise Error, 'maintenance pointer exceeds bounds' if pointer_bytes.bytesize > 4096
          saved_pointer = JSON.parse(pointer_bytes)
          raise Error, 'maintenance profile authority changed' unless saved_pointer.is_a?(Hash) && saved_pointer['profile'] == @profile
          identity = saved_pointer['operationId']
        end
      end
      if (!operation || !operation.key?('preparation')) && identity.is_a?(String) && identity.match?(/\A[0-9a-f-]{36}\z/)
        path = File.join(@state, 'maintenance', identity, 'operation.json')
        if File.file?(path)
          bytes = File.binread(path, 4 * 1024 * 1024 + 1)
          raise Error, 'maintenance authority exceeds bounds' if bytes.bytesize > 4 * 1024 * 1024
          operation = JSON.parse(bytes)
          unless operation['operationId'] == identity && operation['profile'] == @profile
            raise Error, 'maintenance workspace authority changed'
          end
        end
      end
      saved = operation&.dig('preparation', 'coordinationEnvironment') || {}
      raise Error, 'invalid maintenance coordination environment' unless saved.is_a?(Hash) && saved.all? { |key, value| key.is_a?(String) && value.is_a?(String) }
      environment = @env.to_h.dup
      %w[DEV_WORKSPACE_NAME DEV_SESSION_WORKSPACE].each do |key|
        if !read_only && saved[key] && environment[key] && saved[key] != environment[key]
          raise Error, 'maintenance workspace identity conflicts with retained operation'
        end
      end
      environment.merge!(saved.slice('DEV_WORKSPACE_CLAIM_ID', 'DEV_WORKSPACE_NAME', 'DEV_SESSION_SLUG', 'DEV_SESSION_WORKSPACE'))
      entries = registry.entries
      # Status does not prove a live source or authorize startup. Historical
      # services and coordination owners may no longer be registered; the Go
      # controller retains journal/source ownership and exact effect admission.
      selection_environment = read_only ? @env.to_h : environment
      services = read_only ? [] : operation&.fetch('services', []) || []
      raise Error, 'invalid maintenance services' unless services.is_a?(Array) && services.all? { |service| service.is_a?(Hash) }
      services.each do |service|
        entry = entries.find { |item| item.fetch('root') == service['workspace'] }
        unless entry && service['unit'] == "workspace-codex@#{entry.fetch('name')}.service" &&
               service['socket'] == instance_runtime(entry).fetch(:codex)
          raise Error, 'maintenance registered service identity changed'
        end
      end
      claimed_root = selection_environment['DEV_SESSION_WORKSPACE'] unless read_only && workspace
      claimed_name = selection_environment['DEV_WORKSPACE_NAME'] unless read_only && workspace
      claimed = entries.find { |entry| entry.fetch('root') == claimed_root } if claimed_root
      if claimed_root && (!claimed || claimed_name && !claimed_name.empty? && claimed.fetch('name') != claimed_name)
        raise Error, 'maintenance workspace identity conflicts with registry authority'
      end
      requested_root = workspace || request.dig('grant', 'workspace')
      # An operation can span workspaces. A registered captured service (or
      # startup grant, independently validated by Go) owns its execution home;
      # the saved coordination environment still identifies the original owner.
      service_request = services.any? { |service| service['workspace'] == requested_root }
      grant = request['grant']
      if grant
        target = entries.find { |entry| entry.fetch('root') == grant['workspace'] }
        unless target && grant['unit'] == "workspace-codex@#{target.fetch('name')}.service"
          raise Error, 'maintenance startup workspace identity changed'
        end
        service_request ||= requested_root == grant['workspace']
      end
      if requested_root && claimed_root && requested_root != claimed_root && !service_request
        raise Error, 'maintenance workspace roots conflict'
      end
      selected = if requested_root || claimed_root
                   entries.find { |entry| entry.fetch('root') == (requested_root || claimed_root) }
                 elsif claimed_name && !claimed_name.empty?
                   entries.find { |entry| entry.fetch('name') == claimed_name }
                 elsif !services.empty?
                   entries.find { |entry| entry.fetch('root') == services.first.fetch('workspace') }
                 elsif read_only
                   # Profile status reads no native state. Background services
                   # have neither a workspace CWD nor a session environment;
                   # any registered home supplies the controller's CLI context.
                   # Effectful requests still require their exact authority.
                   entries.first
                 else
                   registry.select(environment_name: nil)
                 end
      unless selected && (service_request || !claimed_name || claimed_name.empty? ||
                          claimed_name == selected.fetch('name'))
        raise Error, 'maintenance requires an unambiguous registered workspace'
      end
      expected = codex_home(selected)
      if environment['DEV_WORKSPACE_CODEX_HOME'] && environment['DEV_WORKSPACE_CODEX_HOME'] != expected
        raise Error, 'maintenance workspace Codex home conflicts with registry authority'
      end
      environment = codex_environment(selected).merge(environment.reject do |key, _|
        %w[CODEX_HOME CODEX_SQLITE_HOME DEV_WORKSPACE_CODEX_HOME].include?(key)
      end)
      [environment, selected.fetch('root')]
    end

    def maintenance_command(argv)
      action = argv.shift
      identity = argv.shift
      if action == 'recover-activation'
        return recover_maintenance_activation(identity, argv)
      end
      if action == 'recover-cancel'
        return recover_maintenance_cancellation(identity, argv)
      end
      if action == 'recover-startup'
        return recover_maintenance_startup(identity, argv)
      end
      unless %w[status startup-status cancel recover].include?(action) && argv.empty?
        raise Error, 'maintenance takes status, startup-status, cancel, recover or recover-startup'
      end
      if action == 'status' && !identity
        @out.puts JSON.generate(maintenance_control({'action' => 'active'}))
        return
      end
      require_startup_uuid!(identity)
      if action == 'recover'
        system! 'systemctl', '--user', 'start', "workspace-maintenance@#{identity}.service"
      elsif action == 'startup-status'
        response = maintenance_control({'action' => 'startup-status', 'operationId' => identity})
        raise Error, 'startup status belongs to another operation' unless response.fetch('startup').fetch('operationId') == identity
        @out.puts JSON.generate(response)
      else
        @out.puts JSON.generate(maintenance_control({'action' => action, 'operationId' => identity}, worker: false))
      end
    end

    # An explicit repair executor only finishes a cancellation on the original
    # source. It neither selects itself nor replaces the saved operation owner.
    def recover_maintenance_cancellation(identity, argv)
      require_startup_uuid!(identity)
      options = {}
      OptionParser.new do |opts|
        opts.on('--source PATH') { |value| options[:source] = value }
        opts.on('--from-candidate') { options[:candidate] = true }
      end.parse!(argv)
      unless argv.empty? && options[:source] && options[:candidate]
        raise Error, 'recover-cancel requires --source PATH --from-candidate'
      end
      source = File.realpath(File.expand_path(options.fetch(:source)))
      source_identity = coordination_source_identity(source)
      outputs = coordination_build(source).lines.map(&:strip).reject(&:empty?).uniq
      unless outputs.length == 1 && File.realpath(outputs.first) == File.realpath(package_root)
        raise Error, 'cancellation repair executor must match the exact source build'
      end
      original_env = @env
      operation = maintenance_control({'action' => 'inspect', 'operationId' => identity}).fetch('operation')
      lock = File.join(@state, 'maintenance', identity, 'worker.lock')
      File.open(lock, File::RDWR) do |file|
        raise Error, 'maintenance worker already owns this operation' unless file.flock(File::LOCK_EX | File::LOCK_NB)
        with_candidate_generation_lock do
          operation = maintenance_control({'action' => 'inspect', 'operationId' => identity}).fetch('operation')
          unless operation.fetch('schema') == 2 && operation.fetch('cancelRequested', false) &&
                 !operation.fetch('cutoverIntent', false) && !operation.fetch('sourcesStopped', false) &&
                 !operation.fetch('activationIntent', false) && !operation.fetch('sourceRecovered', false) &&
                 operation.fetch('sourcePackage') == File.realpath(@profile) &&
                 operation.fetch('sourceProfileToken') == profile_link_token &&
                 coordination_source_identity(source) == source_identity
            raise Error, 'cancellation repair requires the unchanged pre-cutover source'
          end
          return if operation.fetch('phase') == 'cancelled' && operation.dig('restoration', 'completed')
          @maintenance_operation = identity
          require_no_unfinished_lifecycle_operations!(operation: 'maintenance cancellation recovery')
          @maintenance_cancel_repair = operation.fetch('sourcePackage')
          @env = @env.to_h.merge(operation.fetch('preparation').fetch('coordinationEnvironment', {}))
                         .merge('INVOCATION_ID' => SecureRandom.hex(16))
          maintenance_control({'action' => 'worker-claim', 'operationId' => identity,
                               'operation' => {'sourcePackage' => File.realpath(@profile), 'sourceProfileToken' => profile_link_token}})
          maintenance_control({'action' => 'source-current', 'operationId' => identity})
        end
        if operation['restoration']
          maintenance_finish_restoration(operation)
        else
          maintenance_cancel_restore(operation)
        end
        @out.puts JSON.generate(maintenance_control({'action' => 'inspect', 'operationId' => identity}))
      end
    ensure
      @env = original_env if original_env
      @maintenance_operation = nil
      @maintenance_cancel_repair = nil
    end

    # Use repaired Ruby orchestration with the retained source's configuration
    # and protocol. Neither the operation owner nor its target is replaced.
    def recover_maintenance_activation(identity, argv)
      require_startup_uuid!(identity)
      options = {}
      OptionParser.new do |opts|
        opts.on('--source PATH') { |value| options[:source] = value }
        opts.on('--from-candidate') { options[:candidate] = true }
      end.parse!(argv)
      unless argv.empty? && options[:source] && options[:candidate]
        raise Error, 'recover-activation requires --source PATH --from-candidate'
      end
      source = File.realpath(File.expand_path(options.fetch(:source)))
      source_identity = coordination_source_identity(source)
      outputs = coordination_build(source).lines.map(&:strip).reject(&:empty?).uniq
      unless outputs.length == 1 && File.realpath(outputs.first) == File.realpath(package_root)
        raise Error, 'activation repair executor must match the exact source build'
      end
      @maintenance_activation_repair = {source: source, identity: source_identity}
      original_env = @env
      @env = @env.to_h.merge('INVOCATION_ID' => SecureRandom.hex(16))
      maintenance_worker_command([identity])
      @out.puts JSON.generate(maintenance_control({'action' => 'inspect', 'operationId' => identity}))
    ensure
      @env = original_env if original_env
      @maintenance_activation_repair = nil
      @maintenance_repair_owner = nil
      @coordination_catalog = @coordination_machine_policy = @coordination_store = nil
    end

    def admit_maintenance_activation_repair!(operation)
      repair = @maintenance_activation_repair
      prepared = operation.fetch('preparation')
      unless coordination_source_identity(repair.fetch(:source)) == repair.fetch(:identity) &&
             operation['schema'] == 2 && operation['cutoverIntent'] && operation['sourcesStopped'] &&
             operation['activationIntent'] && !operation['sourceRecovered'] &&
             operation['activationPackage'] == prepared['candidatePackage'] &&
             operation['activationNative'] == prepared['candidateCodex'] &&
             operation['activationPlansDigest'] == prepared['plansDigest'] &&
             !%w[complete cancelled].include?(operation['phase'])
        raise Error, 'activation repair requires the original post-shutdown forward target'
      end
      @maintenance_repair_owner = operation.fetch('sourcePackage')
      @coordination_catalog = @coordination_machine_policy = @coordination_store = nil
      @system_codex = codex_for_package(package_root)
      @env = @env.to_h.merge(prepared.fetch('coordinationEnvironment', {}))
      unless maintenance_retained_claim?(prepared.fetch('candidatePackage'))
        raise Error, 'activation repair requires its retained machine claim'
      end
      maintenance_verify_source_exit!(operation) if File.realpath(@profile) == operation.fetch('sourcePackage')
      require_no_unfinished_lifecycle_operations!(operation: 'maintenance activation recovery')
    end

    # Only the exact maintenance cutover may validate ownership while its native
    # service is intentionally absent. The engine still proves the incarnation,
    # held claim, fence and current machine mapping from retained state.
    def maintenance_retained_claim?(candidate)
      identity = @maintenance_operation
      return false unless identity

      operation = maintenance_control({'action' => 'inspect', 'operationId' => identity}).fetch('operation')
      prepared = operation.fetch('preparation')
      saved = prepared.fetch('coordinationEnvironment', {})
      unless operation['schema'] == 2 && operation['operationId'] == identity &&
             prepared['switchOperationId'] == identity && operation['profile'] == @profile &&
             operation['sourcePackage'] == prepared['sourcePackage'] &&
             operation['candidatePackage'] == prepared['candidatePackage'] &&
             operation['sourceProfileToken'] == prepared['profileToken'] &&
             operation['cutoverIntent'] && operation['sourcesStopped'] &&
             !%w[complete cancelled].include?(operation['phase']) &&
             candidate == (operation['sourceRecovered'] ? prepared['sourcePackage'] : prepared['candidatePackage']) &&
             %w[DEV_WORKSPACE_CLAIM_ID DEV_SESSION_SLUG DEV_SESSION_WORKSPACE].all? { |key| saved[key].is_a?(String) && !saved[key].empty? && saved[key] == @env[key] }
        return false
      end
      token = profile_link_token
      selected = File.realpath(@profile)
      return true if selected == operation['sourcePackage'] && token == operation['sourceProfileToken']

      startup = maintenance_startup_selection
      authorized = startup.fetch('authorizedProfileToken', '')
      # Profile replacement may succeed before startup authorization is saved.
      # The exact pending stage permits the original grant step to finish.
      target_token = authorized == token || (startup['pending'] && authorized.empty?)
      operation['activationIntent'] && operation['activationPackage'] == candidate &&
        selected == candidate && startup['operationId'] == identity &&
        startup['candidatePackage'] == candidate && target_token &&
        startup['sourceProfileToken'] == operation['sourceProfileToken']
    end

    # After selection, the retained source worker still owns forward recovery.
    # Ordinary commands from that superseded generation remain inadmissible.
    def maintenance_provider_recovery?(target)
      return false unless @maintenance_operation && profile_selects_package?(target)

      operation = maintenance_control({'action' => 'inspect', 'operationId' => @maintenance_operation}).fetch('operation')
      prepared = operation.fetch('preparation')
      invocation = @env.fetch('INVOCATION_ID', '')
      operation['schema'] == 2 && operation['operationId'] == @maintenance_operation &&
        prepared['switchOperationId'] == @maintenance_operation && operation['profile'] == @profile &&
        operation['sourcePackage'] == File.realpath(package_root) && prepared['sourcePackage'] == operation['sourcePackage'] &&
        operation['candidatePackage'] == target && prepared['candidatePackage'] == target &&
        operation['cutoverIntent'] && operation['sourcesStopped'] && operation['activationIntent'] &&
        operation['activationPackage'] == target && !operation['sourceRecovered'] &&
        !%w[complete cancelled].include?(operation['phase']) &&
        !invocation.empty? && operation['workerInvocation'] == invocation
    end

    def start_maintenance_native(plans)
      units = plans.map { |entry, _plan| "workspace-codex@#{entry.fetch('name')}.service" }
      return if units.empty?

      system! 'systemctl', '--user', 'daemon-reload'
      system! 'systemctl', '--user', 'start', *units
      wait_for_codex_sockets
    end

    def require_startup_uuid!(identity)
      raise Error, 'maintenance requires an exact operation UUID' unless identity&.match?(/\A[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\z/)
    end

    def require_startup_only!(identity)
      # A partial, symlinked or malformed full owner is never startup-only.
      path = File.join(@state, 'maintenance', identity)
      raise Error, 'startup recovery belongs to its full operation owner' if File.exist?(path) || File.symlink?(path)
      require_no_foreign_maintenance!
    end

    def startup_grants(plans, native)
      plans.map do |entry, plan|
        {'unit' => "workspace-codex@#{entry.fetch('name')}.service", 'workspace' => entry.fetch('root'),
         'native' => native, 'argvDigest' => plan.digest}
      end
    end

    def observe_existing_startup(selection, plans, native, require_running: false)
      plans.each do |entry, plan|
        unit = "workspace-codex@#{entry.fetch('name')}.service"
        state = portal_service_state(unit)
        if %w[inactive failed].include?(state.fetch('ActiveState')) && state.fetch('MainPID') == '0'
          raise Error, 'startup recovery requires the existing ready native without restart' if require_running
          next
        end
        saved = selection.fetch('launchGrants').find { |grant| grant.fetch('unit') == unit }
        raise Error, 'registered native has no saved startup grant' unless saved
        # Real launches retain their consumed-before-exec attempt and use the
        # existing reconciler. An observation must not replace that evidence.
        next if !require_running && saved.fetch('invocation', '') != ''
        marker_path = registration_marker_path(entry)
        bytes = File.binread(marker_path, REGISTRATION_OUTPUT_MAX_BYTES + 1)
        marker = load_registration_marker(entry)
        unless state.fetch('ActiveState') == 'active' && marker_has_semantics?(marker, native, plan) &&
               live_package_switch_contract?(marker.dig('launch', 'package_root'))
          raise Error, 'existing native registration is not ready for startup observation'
        end
        unless File.binread(marker_path, REGISTRATION_OUTPUT_MAX_BYTES + 1) == bytes
          raise Error, 'existing native registration changed during startup observation'
        end
        maintenance_control({'action' => 'startup-observe-existing', 'operationId' => selection.fetch('operationId'),
                             'grant' => startup_grants([[entry, plan]], native).first,
                             'markerSHA256' => Digest::SHA256.hexdigest(bytes),
                             'startup' => {'candidatePackage' => selection.fetch('candidatePackage'),
                                           'authorizedProfileToken' => profile_link_token}})
      end
    end

    def verify_startup_timers!(package)
      %w[auto-archive tracking-sync].each do |family|
        next unless File.file?(File.join(package, "share/systemd/user/workspace-#{family}@.timer"))
        registry.entries.each do |entry|
          unit = "workspace-#{family}@#{entry.fetch('name')}.timer"
          unless capture!('systemctl', '--user', 'is-enabled', unit).strip == 'enabled' &&
                 capture!('systemctl', '--user', 'is-active', unit).strip == 'active'
            raise Error, 'completed startup timer effects changed'
          end
        end
      end
    end

    def recover_maintenance_startup(identity, argv)
      require_startup_uuid!(identity)
      options = {}
      OptionParser.new do |opts|
        opts.on('--source PATH') { |value| options[:source] = value }
        opts.on('--from-candidate') { options[:candidate] = true }
      end.parse!(argv)
      raise Error, 'recover-startup requires --source PATH' unless argv.empty? && options[:source]
      source = File.realpath(File.expand_path(options.fetch(:source)))
      source_identity = coordination_source_identity(source)
      outputs = coordination_build(source).lines.map(&:strip).reject(&:empty?).uniq
      unless outputs.length == 1 && File.realpath(outputs.first) == File.realpath(package_root)
        raise Error, 'startup recovery executor must match the exact source build'
      end
      action = lambda do
        require_no_unfinished_lifecycle_operations!(operation: 'maintenance startup recovery')
        require_startup_only!(identity)
        raise Error, 'startup recovery source changed' unless coordination_source_identity(source) == source_identity
        selection = maintenance_startup_selection
        selected = File.realpath(@profile)
        token = profile_link_token
        unless selection.fetch('operationId') == identity && selection.fetch('targetEnabled') &&
               selection.fetch('candidatePackage') == selected && token &&
               selection.fetch('sourceProfileToken') == token && selection.fetch('authorizedProfileToken') == token &&
               (selection.fetch('pending') || selection.fetch('enabled'))
          raise Error, 'startup recovery requires the exact same-package enable intent'
        end
        require_coordination_profile_claim!(selected)
        native = File.realpath(codex_for_package(selected))
        plans = with_maintenance_registration_target(selection.fetch('targetEnabled')) { registration_plans(package: selected) }
        saved_grants = selection.fetch('launchGrants').map { |g| g.slice('unit', 'workspace', 'native', 'argvDigest') }
        raise Error, 'startup recovery registered plans changed' unless saved_grants == startup_grants(plans, native)
        expected_pending = pending_codex_target(selected, native, plans)
        pending = pending_codex_update
        raise Error, 'startup recovery pending target changed' if pending && pending != expected_pending
        require_pending_codex_admission! if pending
        verify_registration_semantics!(plans, native)
        observe_existing_startup(selection, plans, native, require_running: true)
        response = maintenance_control({'action' => 'startup-reconcile', 'operationId' => identity,
                                       'startup' => {'candidatePackage' => selected, 'authorizedProfileToken' => token}})
        raise Error, 'startup recovery native readiness remains unproved' unless response.fetch('status') == 'startup-reconciled'
        # Restore only the selected package's ordinary timers. Failure preserves
        # the original pending intent and ready evidence for the same command.
        if selection.fetch('pending')
          configure_auto_archive_services(package: selected)
        else
          verify_startup_timers!(selected)
        end
        unless File.realpath(@profile) == selected && profile_link_token == token &&
               coordination_source_identity(source) == source_identity && pending_codex_update == pending
          raise Error, 'startup recovery completion was superseded'
        end
        retire_pending_codex_update!(pending, token:, maintenance_target: selection.fetch('targetEnabled')) if pending
        result = maintenance_control({'action' => 'startup-finish', 'operationId' => identity,
                                      'startup' => {'candidatePackage' => selected, 'authorizedProfileToken' => token}})
        @out.puts JSON.generate(result)
      end
      if options[:candidate]
        with_candidate_generation_lock { action.call }
      else
        with_current_generation_lock { action.call }
      end
    end

    def maintenance_startup_selection
      path = File.join(@state, 'maintenance', 'startup.json')
      return {'enabled' => false, 'pending' => false} unless File.exist?(path) || File.symlink?(path)

      maintenance_control({'action' => 'startup-status'}).fetch('startup')
    end

    # Startup-only selection also uses a pending grant, but ordinary switches
    # must restore normally. Only a real nonterminal operation holds writers.
    def maintenance_completion_held?
      return false if Dir.glob(File.join(@state, 'maintenance', '**', '*.json')).empty?

      response = maintenance_control({'action' => 'active'})
      response.fetch('status') != 'none' && !%w[complete cancelled].include?(response.fetch('operation').fetch('phase'))
    end

    def maintenance_registration_target
      return @maintenance_registration_target unless @maintenance_registration_target.nil?

      maintenance_startup_selection.fetch('enabled')
    end

    def with_maintenance_registration_target(target)
      previous = @maintenance_registration_target
      @maintenance_registration_target = target
      yield
    ensure
      @maintenance_registration_target = previous
    end

    def maintenance_package_support?(package)
      path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      return false unless File.file?(path)

      contract = parse_strict_json_object(File.binread(path, 64 * 1024 + 1), 'maintenance support contract', 64 * 1024)
      %w[maintenanceStateSchema maintenancePolicy].all? { |key| contract[key].is_a?(Integer) && contract[key] == 2 }
    rescue Error, JSON::ParserError, SystemCallError
      false
    end

    def require_maintenance_held_target!(package)
      path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      contract = parse_strict_json_object(File.binread(path, 64 * 1024 + 1), 'maintenance held-completion target contract', 64 * 1024)
      unless %w[maintenanceStateSchema maintenancePolicy].all? { |key| contract[key].is_a?(Integer) && contract[key] == 2 } && contract['maintenanceHeldCompletionPolicy'].is_a?(Integer) && contract['maintenanceHeldCompletionPolicy'] == 1
        raise Error, 'maintenance target cannot keep completion held; select a capable target'
      end
    rescue SystemCallError => error
      raise Error, "cannot inspect maintenance held-completion target: #{error.class}"
    end

    def maintenance_switch_required?(prepared)
      return false unless maintenance_package_support?(preselection_session_package)
      plans = with_maintenance_registration_target(prepared.fetch('maintenanceTarget')) { registration_plans(package: prepared.fetch('candidatePackage')) }
      return false unless codex_restart_required?(plans, prepared.fetch('candidateCodex'), package: prepared.fetch('candidatePackage'), predecessor: preselection_session_package)
      require_maintenance_held_target!(prepared.fetch('candidatePackage'))
      true
    end

    def maintenance_startup_request(action, prepared, **extra)
      startup = {'candidatePackage' => prepared.fetch('candidatePackage'),
                 'sourceProfileToken' => prepared.fetch('profileToken'),
                 'targetEnabled' => prepared.fetch('maintenanceTarget', maintenance_registration_target)}.merge(extra.transform_keys(&:to_s))
      maintenance_control({'action' => action, 'operationId' => prepared.fetch('switchOperationId'), 'startup' => startup})
    end

    def authorize_maintenance_startup(prepared)
      selection = maintenance_startup_selection
      return unless selection.fetch('pending')
      unless selection.fetch('operationId') == prepared.fetch('switchOperationId') &&
             File.realpath(@profile) == prepared.fetch('candidatePackage')
        raise Error, 'startup selection requires its exact owning activation'
      end
      plans = with_maintenance_registration_target(selection.fetch('targetEnabled')) { registration_plans(package: prepared.fetch('candidatePackage')) }
      grants = startup_grants(plans, prepared.fetch('candidateCodex'))
      maintenance_startup_request('startup-authorize', prepared,
                                 authorizedProfileToken: profile_link_token, launchGrants: grants)
      loop do
        response = maintenance_startup_request('startup-reconcile', prepared, authorizedProfileToken: profile_link_token)
        break if response.fetch('status') == 'startup-reconciled'
        raise Error, 'startup reconciliation returned an unsupported status' unless response.fetch('status') == 'retry-wait'
        sleep 0.1
      end
    end

    def maintenance_native_admission!(entry)
      return if Dir.glob(File.join(@state, 'maintenance', '**', '*.json')).empty?

      response = maintenance_control({'action' => 'active'}, workspace: entry.fetch('root'))
      return if response.fetch('status') == 'none'
      operation = response.fetch('operation')
      return if %w[complete cancelled].include?(operation.fetch('phase'))
      return unless operation.fetch('schema') == 2 || operation.fetch('services').any? { |service| service.fetch('workspace') == entry.fetch('root') }

      startup = maintenance_startup_selection
      unless startup.fetch('pending') && startup.fetch('operationId') == operation.fetch('operationId') && operation.fetch('activationIntent', false)
        raise Error, 'native startup requires the owning maintenance activation grant'
      end
    end

    def maintenance_native_choice
      selection = maintenance_startup_selection
      selection.fetch(selection.fetch('pending') ? 'targetEnabled' : 'enabled')
    end

    def maintenance_native_startup(entry, native, plan)
      selection = maintenance_startup_selection
      return unless selection.fetch('pending')

      maintenance_control({'action' => 'startup-launch', 'operationId' => selection.fetch('operationId'),
                           'invocation' => @env.fetch('INVOCATION_ID', ''), 'pid' => Process.pid,
                           'grant' => {'unit' => "workspace-codex@#{entry.fetch('name')}.service",
                                       'workspace' => entry.fetch('root'), 'native' => native, 'argvDigest' => plan.digest},
                           'startup' => {'candidatePackage' => File.realpath(@profile),
                                         'authorizedProfileToken' => profile_link_token}}, workspace: entry.fetch('root'))
    end

    def maintenance_activation_target!(held: false)
      selection = maintenance_startup_selection
      if held
        response = maintenance_control({'action' => 'active'})
        operation = response.fetch('operation', {})
        token = profile_link_token
        unless private_activation? && response.fetch('status') != 'none' && token &&
               operation['operationId'] == @env['DEV_WORKSPACE_MAINTENANCE_ACTIVATION'] &&
               operation['profile'] == @profile && operation['phase'] == 'activating' &&
               operation['cutoverIntent'] && operation['sourcesStopped'] && operation['activationIntent'] &&
               operation['activationPackage'] == package_root && File.realpath(@profile) == package_root &&
               selection['operationId'] == operation['operationId'] &&
               selection['candidatePackage'] == operation['activationPackage'] &&
               selection['sourceProfileToken'] == operation['sourceProfileToken'] &&
               selection['authorizedProfileToken'] == token
          raise Error, 'held startup selection requires its exact owning activation'
        end
      end
      return selection.fetch('enabled') unless selection.fetch('pending')

      unless @env['DEV_WORKSPACE_MAINTENANCE_ACTIVATION'] == selection.fetch('operationId') &&
             selection.fetch('authorizedProfileToken') == profile_link_token &&
             selection.fetch('candidatePackage') == File.realpath(@profile)
        raise Error, 'pending startup selection requires its owning activation or forward recovery'
      end
      selection.fetch('targetEnabled')
    end

    # Preparation is immutable and lives in the sole Go-owned operation record.
    # The systemd worker, not the portal or caller, owns all waits and recovery.
    def start_maintenance_switch(prepared)
      return false unless maintenance_switch_required?(prepared)
      require_maintenance_held_target!(prepared.fetch('candidatePackage'))

      services = registry.entries.filter_map do |entry|
        unit = "workspace-codex@#{entry.fetch('name')}.service"
        state = portal_service_state(unit)
        next if %w[inactive failed].include?(state.fetch('ActiveState')) && state.fetch('MainPID') == '0'
        raise Error, 'source native service is not settled' unless state.fetch('ActiveState') == 'active'

        service = {'workspace' => entry.fetch('root'), 'unit' => unit, 'pid' => Integer(state.fetch('MainPID')),
                   'socket' => instance_runtime(entry).fetch(:codex)}

        service
      end
      operation = {'schema' => 2, 'operationId' => prepared.fetch('switchOperationId'), 'revision' => 1,
                   'phase' => 'prepared', 'profile' => @profile, 'sourceProfileToken' => prepared.fetch('profileToken'),
                   'sourcePackage' => preselection_session_package, 'candidatePackage' => prepared.fetch('candidatePackage'),
                   'plansDigest' => prepared.fetch('plansDigest'), 'preparation' => prepared,
                   'services' => services, 'participants' => [], 'children' => [], 'blockers' => []}
      # Validate ownership before the operation can notify agents or launch its
      # worker. This short guard never spans readiness or service-drain waits.
      with_transition_lock do
        unless prepared.fetch('profileToken') == profile_link_token &&
               prepared.fetch('sourcePackage') == preselection_session_package &&
               prepared.fetch('sourceIdentity') == coordination_source_identity(prepared.fetch('source'))
          raise Error, 'maintenance source changed during preparation; prepare again'
        end
        require_coordination_profile_claim!(prepared.fetch('candidatePackage'))
        require_available_pending_codex_update!
        maintenance_control({'action' => 'prepare', 'operationId' => operation.fetch('operationId'), 'operation' => operation})
      end
      {'source' => operation.fetch('sourcePackage'), 'candidate' => operation.fetch('candidatePackage')}.each do |name, package|
        root_codex(File.join(package, 'bin/workspace-host'), File.join(@state, 'maintenance', operation.fetch('operationId'), "#{name}-root"))
      end
      unit = "workspace-maintenance@#{operation.fetch('operationId')}.service"
      @err.puts "workspace maintenance #{operation.fetch('operationId')}; waiting with Cancel available"
      system! 'systemctl', '--user', 'start', '--no-block', unit
      worker_stopped = false
      loop do
        current = maintenance_control({'action' => 'inspect', 'operationId' => operation.fetch('operationId')}).fetch('operation')
        if current.fetch('phase') == 'complete'
          @out.puts "workspace package: #{current.fetch('candidatePackage')}"
          return true
        end
        if current.fetch('phase') == 'cancelled'
          raise Error, current['outcome'] == 'source-recovered' ? 'workspace update was not applied; the selected source package was recovered' : 'workspace maintenance cancelled before native cutover'
        end
        if worker_stopped
          raise Error, "workspace maintenance #{operation.fetch('operationId')} requires maintenance recover; journal retained"
        end
        service = capture!('systemctl', '--user', 'show', unit, '--property=ActiveState', '--value').strip
        # Completion may race the service read. Inspect the same operation once
        # more before declaring recovery necessary for a stopped worker.
        worker_stopped = !%w[active activating].include?(service)
        sleep 1 unless worker_stopped
      end
    end

    def maintenance_worker_command(argv)
      claimed = false
      identity = argv.shift
      raise Error, 'maintenance-worker requires one operation UUID' unless argv.empty? && identity&.match?(/\A[0-9a-f-]{36}\z/)
      # Restarts run through the current profile; the retained source remains
      # the protocol owner even after selection changed the profile.
      operation = maintenance_control({'action' => 'inspect', 'operationId' => identity}).fetch('operation')
      owner = operation.fetch('sourcePackage')
      unless File.realpath(owner) == owner && operation.fetch('operationId') == identity
        raise Error, 'maintenance protocol owner changed'
      end
      unless @maintenance_activation_repair || owner == File.realpath(package_root)
        exec(@env.to_h, File.join(owner, 'bin/workspace-host'), 'maintenance-worker', identity)
      end
      lock = File.join(@state, 'maintenance', identity, 'worker.lock')
      File.open(lock, File::RDWR | File::CREAT, 0o600) do |file|
        raise Error, 'maintenance worker already owns this operation' unless file.flock(File::LOCK_EX | File::LOCK_NB)
        @maintenance_operation = identity
        if @maintenance_activation_repair
          with_candidate_generation_lock do
            operation = maintenance_control({'action' => 'inspect', 'operationId' => identity}).fetch('operation')
            admit_maintenance_activation_repair!(operation)
          end
        end
        maintenance_control({'action' => 'worker-claim', 'operationId' => identity,
                             'invocation' => @env.fetch('INVOCATION_ID', ''),
                             'operation' => {'sourcePackage' => File.realpath(@profile), 'sourceProfileToken' => profile_link_token}})
        claimed = true
        loop do
          operation = maintenance_control({'action' => 'inspect', 'operationId' => identity}).fetch('operation')
          return if %w[complete cancelled].include?(operation.fetch('phase'))
          prepared = operation.fetch('preparation')
          if operation.fetch('sourceRecovered', false)
            prepared = prepared.merge('candidatePackage' => prepared.fetch('sourcePackage'),
                                      'candidateCodex' => prepared.fetch('sourceCodex'),
                                      'maintenanceTarget' => prepared.fetch('sourceMaintenanceTarget'),
                                      'plansDigest' => prepared.fetch('sourcePlansDigest'))
          end
          @coordination_attempt = prepared['coordinationAttempt']
          @env = @env.to_h.merge(prepared.fetch('coordinationEnvironment', {}))
          if operation['restoration']
            maintenance_finish_restoration(operation)
            return
          end
          unless operation.fetch('cutoverIntent', false)
            raise Error, 'maintenance source generation changed' unless prepared.fetch('profileToken') == profile_link_token
            begin
              response = maintenance_control({'action' => 'pause', 'operationId' => identity})
            rescue Error => pause_error
              # No native shutdown was admitted. Reconcile notices and stable
              # resumes on the source so a bounded pause failure need not leave
              # every portal conversation held indefinitely.
              maintenance_control({'action' => 'cancel', 'operationId' => identity}, worker: false)
              maintenance_cancel_restore(operation)
              raise pause_error
            end
            if response.fetch('status') == 'cancelled'
              maintenance_cancel_restore(operation)
              return
            end
          end
          activation = nil
          cancelled = false
          with_transition_lock do
            operation = maintenance_control({'action' => 'inspect', 'operationId' => identity}).fetch('operation')
            if operation.fetch('cancelRequested', false) && !operation.fetch('cutoverIntent', false)
              cancelled = true
              next
            end
            unless operation.fetch('cutoverIntent', false) || prepared.fetch('profileToken') == profile_link_token
              raise Error, 'maintenance source profile changed; retain operation for recovery'
            end
            require_available_pending_codex_update!
            # A stop can finish before its checkpoint is saved. Recover that
            # boundary before validation needs the deliberately stopped native
            # service; a restarted pre-activation worker still targets source.
            if operation.fetch('cutoverIntent', false) && !operation.fetch('sourcesStopped', false)
              require_no_retained_snajpagent!(registry.entries)
              maintenance_stop_sources!(operation)
            end
            validate_candidate_preparation!(prepared.fetch('candidatePackage'), prepared:)
            unless operation.fetch('cutoverIntent', false)
              # Persist the restoration set before a stop can lose its reply.
              portals = operation.fetch('drainedPortals', []) + registry.entries.filter_map do |entry|
                unit = "workspace-portal@#{entry.fetch('name')}.service"
                unit if portal_service_state(unit).fetch('ActiveState') == 'active'
              end
              maintenance_control({'action' => 'writers-drained', 'operationId' => identity, 'operation' => {'drainedPortals' => portals.uniq}})
              drain_portal_services
              quiesce_sessions(package_transition: true, maintenance_operation: identity)
              stop = maintenance_control({'action' => 'stop-intent', 'operationId' => identity})
              if stop.fetch('status') == 'cancelled'
                cancelled = true
                next
              end
            end
            operation = maintenance_control({'action' => 'inspect', 'operationId' => identity}).fetch('operation')
            unless operation.fetch('sourcesStopped', false)
              maintenance_stop_sources!(operation)
            end
              @maintenance_drained = true
              maintenance_control({'action' => 'activation-intent', 'operationId' => identity,
                                   'operation' => {'activationPackage' => prepared.fetch('candidatePackage'),
                                                   'activationNative' => prepared.fetch('candidateCodex'),
                                                   'activationPlansDigest' => prepared.fetch('plansDigest')}})
              activation = activate_candidate(prepared.fetch('candidatePackage'), prepared: prepared)
          end
          if cancelled
            maintenance_cancel_restore(operation)
            return
          end
          complete_candidate_activation(activation)
          response = nil
          with_transition_lock do
            raise Error, 'maintenance activation was superseded' unless profile_link_token == activation.fetch('profileToken')
            response = maintenance_control({'action' => 'continue', 'operationId' => identity})
          end
          raise Error, 'maintenance continuation outcome remains unknown; recover the same operation' unless response.fetch('status') == 'continued'
          operation = maintenance_control({'action' => 'inspect', 'operationId' => identity}).fetch('operation')
          outcome = operation.fetch('sourceRecovered', false) ? 'source-recovered' : 'updated'
          maintenance_control({'action' => 'restoration-begin', 'operationId' => identity,
                               'restoration' => {'outcome' => outcome, 'package' => prepared.fetch('candidatePackage'),
                                                 'profileToken' => activation.fetch('profileToken')}})
          operation = maintenance_control({'action' => 'inspect', 'operationId' => identity}).fetch('operation')
          maintenance_finish_restoration(operation)
          return
        end
      end
    rescue StandardError => primary_error
      raise primary_error unless @maintenance_operation && claimed

      recovery_errors = []
      capture_recovery_error(recovery_errors, 'failed to record maintenance recovery status') do
        maintenance_control({'action' => 'recovery-required', 'operationId' => identity})
      end
      raise primary_error if recovery_errors.empty?
      raise Error, ([primary_error.message] + recovery_errors).join('; ')
    ensure
      @maintenance_operation = nil
      @maintenance_drained = nil
      @coordination_attempt = nil
    end

    def maintenance_verify_source_exit!(operation)
      operation.fetch('services').each do |source|
        response = maintenance_control({'action' => 'source-current', 'operationId' => operation.fetch('operationId'),
                                        'unit' => source.fetch('unit')})
        unless response.fetch('status') == 'source-stopped'
          raise Error, 'owned source shutdown failed or processes remain; recover the same operation'
        end
      end
    end

    def maintenance_stop_sources!(operation)
      identity = operation.fetch('operationId')
      operation.fetch('services').each do |source|
        response = maintenance_control({'action' => 'source-current', 'operationId' => identity, 'unit' => source.fetch('unit')})
        next if response.fetch('status') == 'source-stopped'
        raise Error, 'owned source stop is not admitted' unless response.fetch('status') == 'source-current'

        begin
          system! 'systemctl', '--user', 'stop', source.fetch('unit')
        rescue Error
          # A command failure is only reconcilable by the complete, exact
          # terminal proof. Never infer success from the stop return alone.
          maintenance_verify_source_exit!(operation.merge('services' => [source]))
        end
      end
      maintenance_verify_source_exit!(operation)
      maintenance_control({'action' => 'sources-stopped', 'operationId' => identity})
    end

    def maintenance_terminal_sessions(operation)
      operation = maintenance_control({'action' => 'terminal-restoration', 'operationId' => operation.fetch('operationId')}).fetch('operation')
      operation.fetch('terminalIntents', []).map do |intent|
        entry = registry.entries.find { |entry| entry.fetch('root') == intent.fetch('workspace') }
        raise Error, 'maintenance terminal workspace changed' unless entry
        [entry, intent.fetch('slug')]
      end
    end

    def maintenance_restore_writers(operation)
      operation.fetch('drainedPortals', []).each do |unit|
        system! 'systemctl', '--user', 'start', unit
        state = portal_service_state(unit)
        unless state['ActiveState'] == 'active' && state['MainPID'].to_i.positive? && state['ControlPID'] == '0'
          raise Error, 'owned portal writer restoration is not confirmed'
        end
      end
    end

    def maintenance_cancel_restore(operation)
      identity = operation.fetch('operationId')
      cleanup = maintenance_control({'action' => 'cancelled', 'operationId' => identity})
      raise Error, 'pause notice cleanup remains uncertain; recover the same operation' unless cleanup.fetch('status') == 'cancelling'
      with_transition_lock do
        current = maintenance_control({'action' => 'inspect', 'operationId' => identity}).fetch('operation')
        unless current.fetch('operationId') == identity && current.fetch('profile') == @profile &&
               current.fetch('cancelRequested', false) && !current.fetch('cutoverIntent', false) &&
               !%w[complete cancelled].include?(current.fetch('phase')) &&
               current.fetch('sourcePackage') == operation.fetch('sourcePackage') &&
               current.fetch('sourceProfileToken') == operation.fetch('sourceProfileToken') &&
               File.realpath(@profile) == current.fetch('sourcePackage') &&
               profile_link_token == current.fetch('sourceProfileToken')
          raise Error, 'cancellation source or ownership changed; recover the same operation'
        end
        response = maintenance_control({'action' => 'continue', 'operationId' => identity})
        raise Error, 'cancel resume remains uncertain; recover the same operation' unless response.fetch('status') == 'continued'
      end
      maintenance_control({'action' => 'restoration-begin', 'operationId' => identity,
                           'restoration' => {'outcome' => 'cancelled', 'package' => operation.fetch('sourcePackage'),
                                             'profileToken' => operation.fetch('sourceProfileToken')}})
      operation = maintenance_control({'action' => 'inspect', 'operationId' => identity}).fetch('operation')
      maintenance_finish_restoration(operation)
    end

    def maintenance_finish_restoration(operation)
      intent = operation.fetch('restoration')
      identity = operation.fetch('operationId')
      if intent.fetch('outcome') == 'cancelled'
        maintenance_control({'action' => 'cancel-notices', 'operationId' => identity})
      end
      with_transition_lock do
        unless profile_link_token == intent.fetch('profileToken') && File.realpath(@profile) == intent.fetch('package')
          raise Error, 'owned restoration package or profile changed'
        end
        # Native readiness/continuation is already settled. This grants only
        # the recorded sync/start effects; ordinary new-work admission stays shut.
        restore_quiesced_sessions(maintenance_terminal_sessions(operation), package: intent.fetch('package'), maintenance_restoration: identity)
        maintenance_restore_writers({'drainedPortals' => intent.fetch('portals')})
        maintenance_control({'action' => 'restoration-complete', 'operationId' => identity, 'restoration' => intent})
      end
    end

    def require_no_foreign_maintenance!(allow_owner: true)
      return if Dir.glob(File.join(@state, 'maintenance', '**', '*.json')).empty?

      response = maintenance_control({'action' => 'active'})
      return if response.fetch('status') == 'none'
      operation = response.fetch('operation')
      return if %w[complete cancelled].include?(operation.fetch('phase'))
      if allow_owner
        owner = @maintenance_operation || (private_activation? && @env['DEV_WORKSPACE_MAINTENANCE_ACTIVATION'])
        return if owner == operation.fetch('operationId')
      end

      raise Error, 'workspace maintenance must finish or recover before another transition'
    end

    # Only unrelated lifecycle-recovery equality ignores this additive host
    # behavior. Absence here never grants maintenance target admission.
    def maintenance_recovery_contract(contract)
      maintenance_predecessor_contract(contract)
    end

    # Only archive/failed-creation descriptor equality ignores these host fields.
    # This projection grants neither maintenance admission nor journal ownership.
    def maintenance_predecessor_contract(contract)
      pair = %w[maintenanceStateSchema maintenancePolicy]
      absent = pair.none? { |key| contract.key?(key) }
      if absent && Dir.glob(File.join(@state, 'maintenance', '**', '*.json')).any?
        raise Error, 'predecessor cannot recover retained maintenance state'
      end
      known = [1, 2].any? { |value| pair.all? { |key| contract[key].is_a?(Integer) && contract[key] == value } }
      raise Error, 'unsupported maintenance recovery contract' unless absent || known
      %w[maintenanceMcpPolicy maintenanceHeldCompletionPolicy].each do |key|
        if contract.key?(key) && !(contract[key].is_a?(Integer) && contract[key] == 1)
          raise Error, 'unsupported maintenance recovery capability'
        end
      end
      contract.reject { |key, _| (pair + %w[maintenanceMcpPolicy maintenanceHeldCompletionPolicy]).include?(key) }
    end

    def require_compatible_maintenance!(candidate)
      directory = File.join(@state, 'maintenance')
      return unless File.directory?(directory) && !Dir.glob(File.join(directory, '**', '*.json')).empty?

      path = File.join(candidate, 'share/workspace-portal/runtime-contract.json')
      contract = parse_strict_json_object(File.binread(path, 64 * 1024 + 1), 'maintenance reader contract', 64 * 1024)
      unless %w[maintenanceStateSchema maintenancePolicy].all? { |key| contract[key].is_a?(Integer) && contract[key] == 2 }
        raise Error, 'candidate cannot read retained maintenance state; preserve it and recover forward'
      end
    rescue SystemCallError => error
      raise Error, "cannot inspect maintenance compatibility: #{error.class}"
    end
  end
end
