# frozen_string_literal: true

require_relative 'workspace-cleanup-permissions'

module DevSession
  # Readiness is advisory. The ordinary executor repeats its checks while it
  # owns lifecycle locks; this reader never pins refs or publishes an intent.
  module ArchiveCheck
    def archive_check(input, as_is:, archive_preparation_input: nil)
      if archive_preparation_input && (!@communication_invocation || @lifecycle_access)
        raise Error, 'archive preparation requires its synchronous read invocation'
      end
      slug = lookup_slug(input, as_is:)
      blockers = []
      count = 0
      passed = 0
      total = 0
      stage = 0
      advancing = true
      inventory = nil
      monitor_local = nil
      add = lambda do |code, message, path = nil|
        count += 1
        blockers << { 'code' => code, 'message' => message.to_s.byteslice(0, 2048).scrub,
                      'path' => path } if blockers.length < 128
      end
      check = lambda do |code, &block|
        total += 1
        before = count
        begin
          block.call
        rescue WorkspaceAutoArchive::ObservationFailure => e
          add.call(e.code, e.message)
        rescue Error, WorkspaceCoordination::Error, WorkspaceCleanupPermissions::Error, WorkspaceSessionServices::Error, SystemCallError => e
          add.call(code, e.message)
        end
        if count == before
          passed += 1
          stage += 1 if advancing
        else
          advancing = false
        end
      end
      check.call('session') do
        select_tmux_for_slug!(slug, read_only: true)
        reject_conflicting_lifecycle_journal!(slug)
        source = validate_work_directory!(slug)
        raise Error, 'archive destination already exists' if path_exists?(archive_dir(slug))
        raise Error, 'session tracking is not writable' unless File.writable?(source) && File.writable?(File.dirname(source))
        require_ordinary_manifest_ready!(slug, load_portal_manifest(portal_file(slug), required: true))
        validate_tracking_files!(slug)
        session_services(slug).registered?
      end
      check.call('worktrees') do
        inventory = ArchiveCleanup.new(self, slug).discover(clean: false, on_unmanaged: lambda do |path|
          add.call('unmanaged_entry', "Move this entry inside its owning checkout or outside the worktree group: #{path}", path)
        end)
      end
      check.call('conversation') do
        monitor_local = archive_monitor_local_safety(slug)
        if monitor_local && monitor_local.fetch('state') != 'quiescent'
          code = monitor_local.fetch('state') == 'quiesceable' ? 'monitor_observation' : 'monitor_local'
          add.call(code, monitor_local.fetch('reason', 'Monitor local readiness is unproved.'))
        end
        selected = cleanup_session(slug)
        if selected && @authority_dir
          raise Error, "trusted session authority is missing for #{slug}" unless @selected_authority
          validate_authority_session!(slug, selected, require_creation_identity: true)
        end
        manifest = load_portal_manifest(portal_file(slug), required: true)
        if archive_preparation_input && [4, 5].include?(manifest['schema'])
          raise Error, 'archive preparation requires its original Codex root'
        end
        if [4, 5].include?(manifest['schema'])
          pi_lifecycle_capture!(slug, readonly: true)
        elsif manifest.dig('codex', 'thread_id')
          ensure_archive_conversations_ready!(slug, archive_mode: 'archived', monitor_local_checked: true)
          raise Error, 'native identity checker is unavailable' unless @portal_command && !@portal_command.empty?
          team(slug, action: 'require-archive-identities', lifecycle: true, archive_preparation_input:)
        else
          require_threadless_archive_tracking!(slug, manifest, explicit: true)
          require_threadless_archive_runtime!(slug)
          # Only the synchronous portal check or the already admitted executor
          # can name an accepted request. A standalone check gets no exemption.
          operation_id = @lifecycle_access&.dig(:receipt, 'options', 'journalId')
          if archive_preparation_input
            expected = WorkspaceCoordination.parse(archive_preparation_input, limit: 64 * 1024)
            unless expected['originalRoot'] == '' && !expected.key?('codex_targets') &&
                   expected['workspace'] == workspace && expected['slug'] == slug
              raise Error, 'archive preparation does not match threadless tracking'
            end
            operation_id = expected.fetch('journalId')
          end
          require_threadless_conversation_absence!(slug, work_dir(slug), operation_id:,
                                                   archive_mode: operation_id ? 'archived' : nil, threadless_check: true)
        end
      end
      check.call('filesystem') do
        source = validate_work_directory!(slug)
        destination = File.directory?(File.join(workspace, 'archive')) ? File.join(workspace, 'archive') : workspace
        raise Error, 'work and archive directories must be on the same filesystem' unless File.stat(source).dev == File.stat(destination).dev
        raise Error, 'archive parent is not writable' unless File.writable?(destination)
        validate_development_cluster_helpers!
        validate_archive_move_command!
        if inventory
          group = File.join(workspace, 'worktrees', slug)
          containers = inventory.fetch('containers').map { |record| record.fetch('path').empty? ? group : File.join(group, record.fetch('path')) }
          checkouts = inventory.fetch('worktrees').map { |record| File.join(group, record.fetch('path')) }
          administrations = inventory.fetch('worktrees').map { |record| record.fetch('admin_dir') }
          (containers + checkouts + administrations).map { |path| File.dirname(path) }.uniq.each do |parent|
            if containers.include?(parent)
              next if WorkspaceCleanupPermissions.removable_directory?(parent)
            else
              next if File.writable?(parent) && File.executable?(parent)
            end

            add.call('removal_parent_permission', "Archive needs write and search access to this removal parent: #{parent}", parent)
          end
        end
        roots = [source] + (inventory ? inventory.fetch('worktrees').map { |record| File.join(workspace, 'worktrees', slug, record.fetch('path')) } : [])
        roots.each do |root|
          WorkspaceCleanupPermissions.each_directory(root) do |directory|
            if WorkspaceCleanupPermissions.removable_directory?(directory)
              true
            else
              add.call('removal_permission', "Archive cannot obtain directory deletion access: #{directory}", directory)
              false
            end
          end
        end
      end
      check.call('tracking') do
        # The sensitive-session mutation helper installs exclusions. Observation
        # must not call it. Final archival retains its normal sensitive checks.
        unless sensitive_session?(slug)
          validate_tracking_committed!(slug) unless defer_tracking?
          validate_tracking_transition_commit!(slug, refresh: false, local_only: true)
        end
      end
      check.call('coordination') do
        coordination_store.require_lifecycle_idle!(workspace, slug)
        coordination_store.require_lifecycle_capacity!(workspace, slug, 'archive')
      end
      result = { 'schema' => 1, 'workspace' => workspace, 'slug' => slug, 'ready' => count.zero?,
        'passedChecks' => passed, 'totalChecks' => total, 'readyStage' => stage, 'blockerCount' => count, 'blockers' => blockers }
      result['monitorLocal'] = monitor_local if monitor_local
      result
    end

    # A typed observation only. Absence creates no monitor state, while a failed
    # read cannot be mistaken for a stopped request or a remote CI conclusion.
    def archive_monitor_local_safety(slug)
      directory = File.join(@workspace_state_root, 'monitor-operations', Digest::SHA256.hexdigest(workspace))
      return nil unless path_exists?(directory)

      output, = sync_monitor_lifecycle!(slug, 'assess-local')
      raise Error, 'monitor local readiness exceeds its bound' unless output.is_a?(String) && output.bytesize <= 512 * 1024

      result = JSON.parse(output)
      unless result.is_a?(Hash) && %w[quiescent quiesceable blocked].include?(result['state']) &&
             result.fetch('reason', '').is_a?(String) && result.fetch('reason', '').bytesize <= 4096 &&
             result['operationIds'].is_a?(Array) && result['operationIds'].all? { |id| id.is_a?(String) && id.match?(/\A(?:[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\z/) }
        raise Error, 'monitor local readiness returned invalid output'
      end

      result.slice('state', 'reason', 'operationIds')
    rescue JSON::ParserError
      raise Error, 'monitor local readiness returned invalid output'
    end

    def require_archive_check!(slug)
      result = archive_check(slug, as_is: true)
      return if result.fetch('ready')

      raise Error, "archive readiness checks failed:\n- #{result.fetch('blockers').map { |item| item.fetch('message') }.join("\n- ")}"
    end
  end
end
