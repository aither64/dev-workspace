# frozen_string_literal: true

# Schema-1 requests retain their original recovery engine. New requests use a
# shared daemon and reserve only their session scope, never the package lock.
module DevWorkspaceHost
  module CodexProviderHost
    private

    class ProviderCanceled < StandardError; end

    # The package-internal writers consume exact operation/digest proof from
    # the Go runtime/team owner; their acknowledgement precedes dispatch.
    def provider_fork_write_command(entry, action, argv)
      raise Error, 'fork binding consumers are unavailable' unless RUNTIME_CONTRACT['codexProviderBindingStateSchema'] == 4 &&
        RUNTIME_CONTRACT['codexProviderForkTransitionPolicy'] == 2
      raise Error, 'fork writer requires exact operation and proof' unless argv.length == 4
      operation, path, digest, step = argv
      raise Error, 'invalid fork writer step' unless (action == 'fork-reserve' && %w[reserve first-intent].include?(step)) ||
        (action == 'fork-commit' && step == 'commit')
      with_provider_fork_proofs do
        with_current_generation_lock(mode: File::LOCK_SH) do
          require_no_foreign_maintenance!
          if step == 'reserve'
            journal = provider_fork_reserve(entry, operation, path, digest)
            unless %w[committing restoring-terminals].include?(journal['stage'])
              provider_fork_prepare_origins(entry, operation, path, digest) if journal['stage'] == 'preparing'
              provider_fork_pause_sources(entry, operation, path, digest)
            end
          elsif step == 'first-intent'
            provider_fork_first_intent(entry, operation, path, digest)
          else
            provider_fork_commit(entry, operation, path, digest)
            provider_fork_finish_projections(entry, operation, path, digest)
          end
        end
      end
      @out.puts JSON.generate('schema' => 1, 'operationId' => operation, 'step' => step, 'proofDigest' => digest)
    end

    def provider_fork_session_runner(entry,source,slug)
      raise Error,'Codex binding authority capability is unavailable' unless RUNTIME_CONTRACT['codexRuntimeAuthoritySchema']==4
      load_archive_recovery_executor!
      participant=source.fetch(source['strategy'] == 'fork-v2' ? 'origins' : 'participants').find { |p| p.dig('current','key','slug')==slug && p.dig('current','key','member')=='lead' }
      raise Error,'fork lead environment is missing' unless participant
      environment=participant.fetch('thread').fetch('environment').merge('DEV_WORKSPACES_STATE'=>@state,'DEV_WORKSPACE_NAME'=>entry.fetch('name'),
        'DEV_WORKSPACES_CODEX_PROVIDERS'=>@env.fetch('DEV_WORKSPACES_CODEX_PROVIDERS','/etc/dev-workspaces/codex-providers.json'))
      DevSession::Runner.new(workspace:entry.fetch('root'),authority_dir:environment.fetch('DEV_SESSION_AUTHORITY_DIR'),
        tmux_socket:environment.fetch('DEV_SESSION_TMUX_SOCKET'),codex_socket:source.fetch('socket'),codex_command:environment.fetch('DEV_SESSION_CODEX'),
        codex_version:environment.fetch('DEV_SESSION_CODEX_VERSION'),portal_command:environment.fetch('DEV_SESSION_PORTAL_COMMAND'),
        host_profile:@profile,env:environment,require_runtime:false)
    end

    def provider_fork_prepare_origins(entry,operation,path,digest)
      source,=provider_fork_proof(entry,operation,path,digest)
      source.fetch('sessions').each do |slug|
        runner=provider_fork_session_runner(entry,source,slug)
        provider_fork_project(entry,operation,path,digest,slug,'manifest') do
          frozen=source.fetch('rosters').fetch(slug)
          runner.send(:project_provider_manifest!,slug,frozen.fetch('rootThreadId'),frozen.fetch('bindingOriginSchema'),source.fetch('socket'), source['strategy'] == 'fork-v2' ? 4 : 3)
        end
        provider_fork_project(entry,operation,path,digest,slug,'authority') do
          state,=provider_fork_state(entry)
          runner.send(:project_provider_authority!,slug,state.fetch('bindings').fetch(slug),source.fetch('socket'))
        end
      end
    end

    def provider_fork_finish_projections(entry,operation,verified_path,verified_digest)
      verified,=provider_fork_proof(entry,operation,verified_path,verified_digest,verified:true)
      path=verified_path.delete_suffix('.verified');digest=verified.fetch('sourceSnapshotDigest')
      source,=provider_fork_proof(entry,operation,path,digest)
      source.fetch('sessions').each do |slug|
        runner=provider_fork_session_runner(entry,source,slug)
        provider_fork_project(entry,operation,path,digest,slug,'authority') do
          state,=provider_fork_state(entry)
          runner.send(:project_provider_authority!,slug,state.fetch('bindings').fetch(slug),source.fetch('socket'))
        end
      end
      journal,=provider_fork_journal(entry,operation,source,digest)
      return unless journal.fetch('projections').values.all? { |p| p['recovery'] }
      source.fetch('sessions').each do |slug|
        runner=provider_fork_session_runner(entry,source,slug)
        provider_fork_project(entry,operation,path,digest,slug,'terminal') do
          state,=provider_fork_state(entry)
          participant=source.fetch('participants').find { |p| p.dig('current','key','slug')==slug && p.dig('current','key','member')=='lead' }
          next unless participant
          runner.send(:project_provider_terminal!,slug,state.fetch('bindings').fetch(slug),participant.fetch('thread').fetch('id'),
            provider_argv(entry,selected:source.fetch('selection').fetch('provider')),participant['targetModel'] || participant.fetch('thread').fetch('settings').fetch('model'),participant['targetReasoningEffort'] || participant.fetch('thread').fetch('settings').fetch('reasoningEffort'))
        end
      end
    end

    def provider_fork_pause_sources(entry, operation, path, digest)
      source, = provider_fork_proof(entry, operation, path, digest)
      terminal_path = path + '.terminals'
      unless File.exist?(terminal_path)
        atomic_private_file(terminal_path, JSON.generate('schema' => 1, 'workspace' => entry.fetch('name'),
          'root' => entry.fetch('root'), 'socket' => source.fetch('socket'), 'terminals' => []))
      end
      source.fetch('sessions').each do |slug|
        binding = provider_locked(entry) do
          state, = provider_fork_state(entry)
          provider_fork_operation!(state, source)
          frozen = source.fetch('state').fetch('bindings').fetch(slug)
          raise Error, 'provider source pause binding changed' unless state.dig('bindings', slug) == frozen
          frozen
        end
        participant = source.fetch('participants').find { |p| p.dig('current', 'key', 'slug') == slug && p.dig('current', 'key', 'member') == 'lead' }
        next unless participant || source['strategy'] == 'fork-v1'
        raise Error, 'provider source pause lead is missing' unless participant
        provider_fork_session_runner(entry, source, slug).send(:project_provider_source_pause!, slug, binding, participant.fetch('thread').fetch('id'), terminal_path)
      end
    end

    # The parent owns package/worker/creation admission, never request.lock,
    # while Go keeps runtime/team ownership across both synchronous callbacks.
    def provider_fork_run_helper(entry, operation)
      admitted = false
      provider_fork_worker_ownership(entry, operation) do
        admitted = true
        operation = provider_locked(entry) do
          state = provider_state(entry)
          current = state.fetch('operation')
          raise Error, 'fork worker operation changed' unless current['id'] == operation['id'] && ProviderBindings.fork_strategy?(current['strategy'])
          path = File.join(provider_directory(entry), "#{current.fetch('id')}.snapshot.json")
          raise Error, 'fork snapshot path changed' if current['snapshot'] && current['snapshot'] != path
          if current['phase'] == 'waiting' && !File.exist?(path)
            unless current['catalogDigest'] == provider_catalog.fetch('digest')
              raise Error, 'provider configuration changed; retain the original request'
            end
            if !current['session']
              pending = Dir[File.join(entry.fetch('root'), 'worktrees', '.locks', '*.{creation,fork}.json')].any? do |path|
                journal = JSON.parse(read_private_json_file!(path, 'provider pending creation', maximum: 64 * 1024))
                path.end_with?('.fork.json') || journal['state'] == 'creating' && !state.fetch('sessions', {})[journal.fetch('slug')]
              end
              if pending
                current['stage'], current['blockers'] = 'waiting-creation', ['A session creation is still running.']
                provider_write_state(entry, state)
                next nil
              end
            end
            roots = provider_scoped_sessions(entry, state, current['session'])
            if current['session'] && roots != current['roots']
              provider_finish(state, 'failed', 'The selected session conversation changed. Select its provider again.')
              provider_write_state(entry, state)
              next nil
            end
            if current['snapshot']
              raise Error, 'fork frozen scope changed' unless current['roots'] == roots && current['sessions'] == roots.keys.sort
            else
              current['roots'], current['sessions'] = roots, roots.keys.sort
              current['snapshot'] = File.join(provider_directory(entry), "#{current.fetch('id')}.snapshot.json")
              current['stage'], current['blockers'] = 'accepted', []
              provider_write_state(entry, state)
            end
          end
          JSON.parse(JSON.generate(current.merge('snapshot' => path)))
        end
        return unless operation
        if operation['sessions'].empty?
          raise Error, 'reserved fork lost its scope' unless operation['phase'] == 'waiting' && !operation['session']
          return provider_fork_selection_only(entry, operation, {'scope' => 'workspace', 'provider' => operation.fetch('target')}, [])
        end
        args = ['codex-provider', 'fork-run', '--workspace', entry.fetch('root'), '--state-root', @state,
          '--socket', instance_runtime(entry).fetch(:codex), '--host-profile', @profile,
          '--authority', instance_runtime(entry).fetch(:authority), '--snapshot', operation.fetch('snapshot'),
          '--target', operation.fetch('target'), '--operation', operation.fetch('id')]
        environment = codex_environment(entry)
        environment.merge!(provider_thread_environment(entry, operation.fetch('sessions').first)) unless File.exist?(operation.fetch('snapshot'))
        environment.merge!('DEV_WORKSPACES_STATE' => @state, 'DEV_WORKSPACE_NAME' => entry.fetch('name'), 'DEV_WORKSPACES_PROFILE' => @profile)
        output = capture_env!(environment, File.join(preselection_session_package, 'bin/workspace-portal'), *args)
        raise Error, 'fork helper acknowledgement exceeds bounds' if output.bytesize > 4096
        base = {'schema' => Integer, 'operationId' => String, 'verified' => :bool}
        result = ProviderBindings.parse(output, 4096, base.merge('previousStateDigest?' => String, 'reason?' => String, 'monitorOperationId?' => String))
        raise Error, 'fork helper acknowledgement changed' unless result['schema'] == 1 && result['operationId'] == operation['id']
        if result['verified']
          ProviderBindings.shape!(result, base)
          result
        else
          ProviderBindings.shape!(result, base.merge('previousStateDigest' => String, 'reason' => String, 'monitorOperationId?' => String))
          raise Error, 'fork capture readiness proof changed' unless ProviderBindings.digest?(result['previousStateDigest']) &&
            %w[source_active source_unproved source_queued monitor_unproved].include?(result['reason'])
          if result.key?('monitorOperationId')
            raise Error, 'fork monitor identity is invalid' unless result['reason'] == 'monitor_unproved' &&
              result['monitorOperationId'].match?(/\A(?:[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\z/)
          end
          provider_fork_capture_wait(entry, operation, result)
        end
      end
    rescue StandardError
      raise unless admitted
      provider_fork_restore_canceled(entry, operation)
      provider_locked(entry) do
        state,=provider_fork_state(entry)
        if state.dig('operation','id')==operation['id'] && state.dig('operation','stage')=='restoring-terminals' && state.dig('operation','phase')!='applied'
          provider_finish(state,'recovery-required','Provider changed. Finish the original child projections; terminal synchronization may be required.')
          provider_write_state(entry,state)
        end
      end
      raise
    end

    # This observation is not a reservation or native result. Only the exact
    # still-waiting request may receive feedback; newer work retains authority.
    def provider_fork_capture_wait(entry, operation, result)
      provider_locked(entry) do
        state = provider_state(entry)
        current = state['operation']
        raw = read_private_json_file!(provider_state_path(entry), 'fork provider state', maximum: ProviderBindings::STATE_LIMIT)
        next unless current == operation && current['phase'] == 'waiting' && !current['cancelRequested'] &&
          Digest::SHA256.hexdigest(raw) == result['previousStateDigest']
        path = File.join(provider_directory(entry), "#{current.fetch('id')}.snapshot.json")
        raise Error, 'fork capture waiting path changed' unless current['snapshot'] == path
        retained = ['', '.journal', '.verified', '.evidence', '.terminals', '.progress', '.settings-mismatch.json'].any? do |suffix|
          begin
            File.lstat(path + suffix)
            true
          rescue Errno::ENOENT
            false
          end
        end
        next if retained
        current['stage'] = 'draining'
        current['blockers'] = [{
          'source_active' => 'Waiting for source work to finish.',
          'source_unproved' => 'Source readiness could not be verified. The provider switch is held.',
          'source_queued' => 'Waiting for queued work to finish. The switch has not moved or removed it.',
          'monitor_unproved' => 'Monitoring work has not been proved finished. Check the original monitor operation before retrying.'
        }.fetch(result['reason'])]
        current['blockers'][0] += " Monitor: #{result['monitorOperationId']}." if result['monitorOperationId']
        current['updatedAt'] = Time.now.utc.iso8601
        provider_write_state(entry, state)
      end
      nil
    end

    def provider_fork_restore_canceled(entry, operation)
      with_current_generation_lock(mode: File::LOCK_SH) do
        require_no_foreign_maintenance!
        File.open(File.join(provider_directory(entry), 'fork-worker.lock'), File::RDWR | File::CREAT, 0600) do |worker|
          return unless worker.flock(File::LOCK_EX | File::LOCK_NB)
          current = provider_locked(entry) { provider_state(entry)['operation'] }
          return unless current && current['id'] == operation['id'] && current['phase'] == 'canceled' && current['snapshot']
          path = current.fetch('snapshot')
          return unless File.exist?(path + '.terminals')
          raw = read_private_json_file!(path, 'fork source proof', maximum: nil)
          source, = provider_fork_proof(entry, current.fetch('id'), path, Digest::SHA256.hexdigest(raw))
          journal, = provider_fork_journal(entry, current.fetch('id'), source, Digest::SHA256.hexdigest(raw))
          raise Error, 'canceled fork has unresolved native intent' unless journal['participants'].all? { |p| p['state'] == 'not-attempted' } &&
            journal['projections'].values.all? { |p| p['manifest'] && p['authority'] }
          provider_restore_terminals(entry, path)
        end
      end
    end

    def provider_fork_state(entry)
      raw = read_private_json_file!(provider_state_path(entry), 'fork provider state', maximum: ProviderBindings::STATE_LIMIT)
      state = ProviderBindings.decode_binding_state(raw, workspace: entry.fetch('name'), root: entry.fetch('root'),
        socket: instance_runtime(entry).fetch(:codex), catalog: provider_catalog.fetch('catalog'))
      [JSON.parse(JSON.generate(state)), raw]
    end

    def provider_fork_binding_write_allowed!(state, operation = nil)
      o = state['operation']
      if o && ProviderBindings.fork_strategy?(o['strategy']) && o['stage'] == 'committing' && o['id'] != operation
        raise Error, 'sealed provider commit requires its original operation'
      end
    end

    def provider_fork_origin_reservation(state, participants)
      b = ProviderBindings
      catalog = provider_catalog.fetch('catalog')
      b.validate_bindings(state, catalog: catalog)
      candidate = JSON.parse(JSON.generate(state))
      changed, keys, sessions = {}, [], {}
      participants.each do |current|
        b.shape!(current, b::CURRENT)
        k = current.fetch('key')
        selection = state.fetch('sessions', {})[k['slug']]
        effective = b.worker_provider(state, k)
        b.refuse!('unproved origin reservation') unless b.key?(k) && k['workspace'] == state['root'] && current['eligible'] &&
          current['socket'] == state['socket'] && !keys.include?(k) && current['provider'] == effective
        keys << k
        old = state.fetch('bindings', {})[k['slug']]
        b.refuse!('origin reservation revision changed') unless current['expectedRevision'] == (old ? old['revision'] : 0)
        if old
          b.refuse!('origin incarnation changed') unless old.values_at('rootThreadId', 'incarnation') == k.values_at('rootThreadId', 'incarnation')
        end
        if old && old['conversations'].key?(k['originalThreadId'])
          b.resolve_current(state, current)
        else
          b.refuse!('required original binding missing') if current['bindingRequired']
          candidate['bindings'] ||= {}
          session = candidate['bindings'][k['slug']] ||= {'rootThreadId' => k['rootThreadId'], 'incarnation' => k['incarnation'], 'conversations' => {}}
          session['conversations'][k['originalThreadId']] = {'member' => k['member'], 'threadId' => k['originalThreadId'], 'provider' => current['provider']}
          changed[k['slug']] = true
        end
        sessions[k['slug']] ||= []
        sessions[k['slug']] << k
      end
      b.refuse!('frozen scope has no original lead') unless !participants.empty? && sessions.values.all? { |rows| rows.any? { |k| k['member'] == 'lead' } }
      unless changed.empty?
        revision = state.fetch('bindingRevision', 0)
        b.refuse!('binding revision exhausted') unless revision < b::UINT64_MAX
        candidate['schema'], candidate['bindingRevision'] = (state['schema'] == 4 || state.dig('operation', 'strategy') == 'fork-v2' ? 4 : 3), revision + 1
        changed.each_key { |slug| candidate['bindings'][slug]['revision'] = revision + 1 }
      end
      if state.dig('operation', 'strategy') == 'fork-v2'
        candidate['schema'] = 4
        candidate['workers'] ||= {}
      end
      b.validate_bindings(candidate, catalog: catalog)
      # Reserve room for every maximum-size returned ID and seal reference before
      # the first fork. Nothing is pruned to make a transition fit.
      b.refuse!('intended collective binding exceeds bounds') if JSON.generate(candidate).bytesize + 1024 + participants.length * (512 + 36 + 64 + 128) > b::STATE_LIMIT
      candidate
    end

    # Reuse syntax trees only within one synchronous writer callback. File reads,
    # digest checks and live ownership/admission still run on every access. Large
    # proofs remain supported; they simply exceed this optional retention budget.
    PROVIDER_FORK_PROOF_CACHE_BYTES = 64 * 1024 * 1024

    def with_provider_fork_proofs
      previous = @provider_fork_proofs
      @provider_fork_proofs = {entries: {}, bytes: 0}
      yield
    ensure
      @provider_fork_proofs = previous
    end

    def freeze_provider_fork_proof(value)
      case value
      when Hash
        value.each { |key, child| key.freeze; freeze_provider_fork_proof(child) }
      when Array
        value.each { |child| freeze_provider_fork_proof(child) }
      end
      value.freeze
    end

    def provider_fork_proof(entry, operation, path, digest, verified: false)
      expected = File.join(provider_directory(entry), "#{operation}.snapshot.json") + (verified ? '.verified' : '')
      raise Error, 'fork proof identity changed' unless operation.match?(PROVIDER_OPERATION_ID) && path == expected && digest.match?(SHA256_HEX)
      maximum = verified ? ProviderBindings::EVIDENCE_LIMIT : nil
      raw = read_private_json_file!(path, 'fork source proof', maximum:)
      raise Error, 'fork proof digest changed' unless Digest::SHA256.hexdigest(raw) == digest
      fields = %w[schema strategy operationId workspace root socket catalogDigest sourcePackage]
      fields += verified ? %w[sourceSnapshotDigest proofs] : %w[previousStateDigest state selection sessions socketIdentity rosters participants]
      key = [path, digest]
      cache = @provider_fork_proofs
      proof = cache && cache[:entries][key]
      unless proof
        proof = freeze_provider_fork_proof(ProviderBindings.parse(raw, maximum, Hash))
        if cache && cache[:bytes] + raw.bytesize <= PROVIDER_FORK_PROOF_CACHE_BYTES
          cache[:entries][key] = proof
          cache[:bytes] += raw.bytesize
        end
      end
      fields += %w[origins unchanged].select { |key| proof.key?(key) } if !verified && proof['strategy'] == 'fork-v2'
      raise Error, 'fork proof fields changed' unless proof.keys.sort == fields.sort
      raise Error, 'fork proof ownership changed' unless ProviderBindings.fork_strategy?(proof['strategy']) && proof['schema'] == ProviderBindings.fork_format(proof['strategy']) &&
        proof['operationId'] == operation && proof['workspace'] == entry.fetch('name') && proof['root'] == entry.fetch('root') &&
        proof['socket'] == instance_runtime(entry).fetch(:codex) && proof['catalogDigest'] == provider_catalog.fetch('digest') &&
        proof['sourcePackage'] == preselection_session_package
      unless verified
        raise Error, 'fork frozen origin schemas changed' unless proof['rosters'].is_a?(Hash) && proof['sessions'].is_a?(Array) && proof['rosters'].keys.sort == proof['sessions'].sort &&
          proof['rosters'].values.all? { |r| r.is_a?(Hash) && r.keys.sort == %w[bindingOriginSchema incarnation revision rootThreadId] &&
            r['bindingOriginSchema'].is_a?(Integer) && [1,2,3].include?(r['bindingOriginSchema']) }
        raise Error, 'fork frozen browser records changed' unless proof['participants'].is_a?(Array) && proof['participants'].all? { |p|
          p.is_a?(Hash) && (r = p['browserRecords']).is_a?(Hash) && r.keys.sort == %w[activityFinal nextSettings] &&
            [r['nextSettings'],r['activityFinal']].all? { |v| v.nil? || v.is_a?(Hash) } &&
            (r['nextSettings'].nil? || r['nextSettings']['requestId'].to_s.empty? && r['nextSettings']['epoch'].to_s.empty?) }
      end
      [proof, raw]
    end

    def provider_fork_operation!(state, source)
      fields = %w[id strategy target catalogDigest session sessions roots inherit snapshot worker expectedRevision model reasoningEffort sourceModel sourceReasoningEffort automatic]
      raise Error, 'fork operation or scope changed' unless state['operation'] && source['state']['operation'] &&
        state['operation'].values_at(*fields) == source['state']['operation'].values_at(*fields)
    end

    def provider_fork_journal(entry, operation, source, digest)
      path = File.join(provider_directory(entry), "#{operation}.snapshot.json.journal")
      raw = read_private_json_file!(path, 'fork journal', maximum: ProviderBindings::EVIDENCE_LIMIT)
      journal = ProviderBindings.decode_fork_journal(raw, source: source.fetch('state'), catalog: provider_catalog.fetch('catalog'))
      raise Error, 'fork journal source changed' unless journal['sourceSnapshotDigest'] == digest && journal['sourcePackage'] == source['sourcePackage']
      [JSON.parse(raw), path]
    end

    # Read-only saved proof under generation SH and request.lock, shared by
    # daemon startup and committed-recovery acknowledgement. No child is promoted.
    def provider_fork_daemon_startup!(entry)
      raise Error, 'fork startup capability is unavailable' unless RUNTIME_CONTRACT.values_at(
        'codexProviderBindingStateSchema', 'codexProviderForkTransitionPolicy', 'codexRuntimeAuthoritySchema') == [4, 2, 4]
      state, = provider_fork_state(entry)
      operation = state.fetch('operation')
      completed = operation['phase'] == 'applied' && operation['stage'] == 'restoring-terminals'
      raise Error, 'fork startup has no saved reservation' unless ProviderBindings.fork_strategy?(operation['strategy']) &&
        (%w[applying recovery-required].include?(operation['phase']) || completed)
      path = operation.fetch('snapshot')
      raw = read_private_json_file!(path, 'fork source proof', maximum: nil)
      source, = provider_fork_proof(entry, operation.fetch('id'), path, Digest::SHA256.hexdigest(raw))
      provider_fork_operation!(state, source)
      raise Error, 'fork startup receipt changed' unless state.fetch('receipts', {})[operation['id']] ==
        source.fetch('state').fetch('receipts', {})[operation['id']]
      journal, = provider_fork_journal(entry, operation.fetch('id'), source, Digest::SHA256.hexdigest(raw))
      if completed && !journal.fetch('projections').values.all? { |p| %w[manifest authority recovery terminal].all? { |kind| p[kind] } }
        raise Error, 'completed fork has incomplete projections'
      end
      if operation['stage'] == 'restoring-terminals'
        verified_path = path + '.verified'
        verified_raw = read_private_json_file!(verified_path, 'fork verified proof', maximum: ProviderBindings::EVIDENCE_LIMIT)
        provider_fork_proof(entry, operation.fetch('id'), verified_path, Digest::SHA256.hexdigest(verified_raw), verified: true)
        sealed = read_private_json_file!(path + '.evidence', 'fork binding evidence', maximum: ProviderBindings::EVIDENCE_LIMIT)
        seal = ProviderBindings.decode_evidence(state, sealed, operation.fetch('id'), Digest::SHA256.hexdigest(sealed))
        raise Error, 'fork startup commit proof changed' unless seal['snapshotDigest'] == Digest::SHA256.hexdigest(verified_raw) &&
          seal['participants'].length == journal['participants'].length
        selection = source.fetch('selection')
        selected = provider_fork_selection_applied?(state, selection)
        raise Error, 'fork startup committed selection changed' unless selected
        journal['participants'].zip(seal['participants']).each do |participant, row|
          key = participant.fetch('current').fetch('key')
          bound = state.fetch('bindings').fetch(key.fetch('slug')).fetch('conversations').fetch(key.fetch('originalThreadId'))
          raise Error, 'fork startup committed binding changed' unless participant['state'] == 'verified' && row['key'] == key &&
            row['oldThreadId'] == participant['sourceThreadId'] && row['newThreadId'] == participant['childThreadId'] &&
            row['oldProvider'] == participant['current']['provider'] && row['newProvider'] == operation['target'] &&
            state.dig('bindings', key['slug'], 'revision') == seal['committedBindingRevision'] &&
            bound.values_at('threadId', 'provider', 'operationId', 'evidenceDigest') ==
              [participant['childThreadId'], operation['target'], operation['id'], Digest::SHA256.hexdigest(sealed)]
        end
      else
        raise Error, 'fork startup source selection changed' unless state['active'] == source.fetch('state').fetch('active')
        journal.fetch('participants').each { |participant| ProviderBindings.resolve_current(state, participant.fetch('current')) }
      end
      nil
    end

    # Called synchronously by the Go runtime/team lock owner. This callback owns
    # request.lock only; it never reacquires runtime/team locks or trusts a supplied
    # replacement state. Its acknowledgement follows the durable fence write.
    def provider_fork_reserve(entry, operation, path, digest)
      require_current_package_generation!
      require_no_foreign_maintenance!
      proof, = provider_fork_proof(entry, operation, path, digest)
      provider_locked(entry) do
        state, raw = provider_fork_state(entry)
        provider_fork_binding_write_allowed!(state, operation)
        raise Error, 'fork operation changed' unless state.dig('operation', 'id') == operation && ProviderBindings.fork_strategy?(state.dig('operation', 'strategy'))
        if state.dig('operation', 'stage') == 'restoring-terminals'
          # The original commit writer alone may reconcile a lagging journal.
          # This acknowledgement checks its sealed current routes, without
          # reserving or pausing the old source or running any projector.
          provider_fork_daemon_startup!(entry)
          journal, = provider_fork_journal(entry, operation, proof, digest)
          plan = registration_plan_for(entry, package: preselection_session_package)
          unless marker_matches_plan?(entry, load_registration_marker(entry), File.realpath(active_codex), plan)
            raise Error, 'fork recovery managed native launch changed'
          end
          return journal
        end
        if %w[applying recovery-required].include?(state.dig('operation', 'phase')) && %w[preparing forking verifying].include?(state.dig('operation', 'stage'))
          provider_fork_operation!(state, proof)
          journal, = provider_fork_journal(entry, operation, proof, digest)
          raise Error, 'fork preparing reservation changed' unless state['active'] == proof['state']['active'] &&
            proof['sessions'].all? { |slug| state.dig('bindings', slug) == proof['state'].dig('bindings', slug) &&
              state.fetch('sessions', {})[slug] == proof['state'].fetch('sessions', {})[slug] } &&
            %w[preparing forking verifying].include?(journal['stage']) && journal['participants'].none? { |p| p['state'] == 'intent' }
          journal['participants'].each { |p| ProviderBindings.resolve_current(state, p['current']) }
          if journal['participants'].any? { |p| %w[known-child verified].include?(p['state']) }
            plan = registration_plan_for(entry, package: preselection_session_package)
            unless marker_matches_plan?(entry, load_registration_marker(entry), File.realpath(active_codex), plan)
              raise Error, 'fork recovery managed native launch changed'
            end
          end
          return journal # Existing origin reservation, never dispatch permission.
        end
        raise ProviderCanceled if provider_fork_control(entry, operation)['cancelRequested'] || %w[canceled failed].include?(state.dig('operation', 'phase'))
        raise Error, 'fork source changed before reservation' unless Digest::SHA256.hexdigest(raw) == proof['previousStateDigest'] && state.dig('operation', 'phase') == 'waiting'
        participants = proof.fetch(proof['strategy'] == 'fork-v2' ? 'origins' : 'participants').map { |p| p.fetch('current') }
        candidate = provider_fork_origin_reservation(state, participants)
        candidate['operation'] = state.fetch('operation').merge('phase' => 'applying', 'stage' => 'preparing', 'snapshot' => path)
        raise Error, 'fork origin candidate differs from locked proof' unless candidate == proof.fetch('state')
        rows = proof.fetch('participants').map do |p|
          current = JSON.parse(JSON.generate(p.fetch('current')))
          current['bindingRequired'] = true
          current['expectedRevision'] = candidate.fetch('bindings').fetch(current['key']['slug']).fetch('revision')
          resolved = ProviderBindings.resolve_current(candidate, current)
          raise Error, 'fork source thread changed' unless resolved['threadId'] == p.fetch('thread').fetch('id')
          {'current' => current, 'sourceThreadId' => resolved['threadId'], 'state' => 'not-attempted'}
        end
        journal = {'schema' => proof.fetch('schema'), 'strategy' => proof.fetch('strategy'), 'operationId' => operation, 'workspace' => proof['workspace'], 'root' => proof['root'],
          'socket' => proof['socket'], 'catalogDigest' => proof['catalogDigest'], 'sourcePackage' => proof['sourcePackage'], 'selection' => proof.fetch('selection'),
          'sessions' => proof.fetch('sessions'), 'sourceSnapshotDigest' => digest, 'reservationRevision' => candidate.fetch('bindingRevision'),
          'stage' => 'preparing', 'participants' => rows, 'projections' => proof.fetch('sessions').to_h { |slug| [slug, %w[manifest authority recovery terminal].to_h { |key| [key, false] }] }}
        ProviderBindings.decode_fork_journal(JSON.generate(journal), source: candidate, catalog: provider_catalog.fetch('catalog'))
        raise Error, 'intended fork journal exceeds bounds' if JSON.generate(journal).bytesize + rows.length * (512 + 64 + 128) > ProviderBindings::EVIDENCE_LIMIT
        # Journal intent precedes the first binding/requirement mutation. Its
        # exact candidate can be published forward after interruption.
        journal_path = path + '.journal'
        if File.exist?(journal_path)
          saved = JSON.parse(read_private_json_file!(journal_path, 'fork reservation journal', maximum: ProviderBindings::EVIDENCE_LIMIT))
          raise Error, 'fork reservation journal changed' unless saved == journal
        else
          atomic_private_file(journal_path, JSON.generate(journal))
        end
        provider_write_state(entry, candidate)
        journal
      end
    end

    def provider_fork_commit(entry, operation, path, digest)
      require_current_package_generation!
      require_no_foreign_maintenance!
      verified, = provider_fork_proof(entry, operation, path, digest, verified: true)
      source_path = File.join(provider_directory(entry), "#{operation}.snapshot.json")
      source_digest = verified.fetch('sourceSnapshotDigest')
      source, = provider_fork_proof(entry, operation, source_path, source_digest)
      provider_locked(entry) do
        state, = provider_fork_state(entry)
        provider_fork_binding_write_allowed!(state, operation)
        raise Error, 'fork commit operation changed' unless state.dig('operation', 'id') == operation && ProviderBindings.fork_strategy?(state.dig('operation', 'strategy'))
        journal, journal_path = provider_fork_journal(entry, operation, source, source_digest)
        provider_fork_operation!(state, source)
        rows = journal.fetch('participants')
        raise Error, 'fork verification is incomplete' unless rows.all? { |p| p['state'] == 'verified' } && verified.fetch('proofs').length == rows.length
        rows.zip(verified.fetch('proofs')).each do |p, bytes|
          raise Error, 'fork verification bytes changed' unless Digest::SHA256.hexdigest(bytes) == p['verificationDigest']
          v = ProviderBindings.parse(bytes, ProviderBindings::EVIDENCE_LIMIT,
            {'key' => ProviderBindings::KEY, 'sourceThreadId' => String, 'childThreadId' => String, 'provider' => String,
             'historyDigest' => String, 'settingsDigest' => String, 'titleDigest' => String})
          raise Error, 'fork verification digest is invalid' unless %w[historyDigest settingsDigest titleDigest].all? { |key| ProviderBindings.digest?(v[key]) }
          raise Error, 'fork verification identity changed' unless v.values_at('key', 'sourceThreadId', 'childThreadId', 'provider') ==
            [p['current']['key'], p['sourceThreadId'], p['childThreadId'], journal['selection']['provider']]
        end
        seal_path = source_path + '.evidence'
        if File.exist?(seal_path)
          sealed = read_private_json_file!(seal_path, 'sealed fork evidence', maximum: ProviderBindings::EVIDENCE_LIMIT)
          seal = JSON.parse(sealed)
          evidence_state = state.merge('bindingRevision' => [state.fetch('bindingRevision'), seal.fetch('committedBindingRevision')].max)
          seal = ProviderBindings.decode_evidence(evidence_state, sealed, operation, Digest::SHA256.hexdigest(sealed))
          expected_rows = rows.map do |p|
            k = p['current']['key']; prior = source.fetch('state').fetch('bindings').fetch(k['slug']).fetch('conversations').fetch(k['originalThreadId'])
            row = {'key' => k, 'oldThreadId' => p['sourceThreadId'], 'newThreadId' => p['childThreadId'],
              'oldProvider' => p['current']['provider'], 'newProvider' => journal['selection']['provider']}
            row.merge!('previousOperationId' => prior['operationId'], 'previousEvidenceDigest' => prior['evidenceDigest']) if prior['operationId']
            row
          end
          raise Error, 'fork sealed snapshot or participants changed' unless seal['snapshotDigest'] == digest && seal['participants'] == expected_rows
          committed = rows.all? do |p|
            k = p['current']['key']; c = state.dig('bindings', k['slug'], 'conversations', k['originalThreadId'])
            c && c.values_at('threadId', 'provider', 'operationId', 'evidenceDigest') ==
              [p['childThreadId'], journal['selection']['provider'], operation, Digest::SHA256.hexdigest(sealed)] &&
              state.dig('bindings', k['slug'], 'revision') == seal['committedBindingRevision']
          end
          selection = journal['selection']
          selected = provider_fork_selection_applied?(state, selection)
          if committed && selected && state.dig('operation', 'stage') == 'restoring-terminals'
            journal['stage'] = 'restoring-terminals'
            atomic_private_file(journal_path, JSON.generate(journal))
            return state
          end
          raise Error, 'sealed fork commit has a third state' unless state['bindingRevision'] == seal['previousBindingRevision'] && state.dig('operation', 'stage') == 'committing'
        end
        rows.each { |p| ProviderBindings.resolve_current(state, p['current']) }
        state['operation']['stage'] = 'committing'
        provider_write_state(entry, state) # Survives a seal-before-state crash.
        journal['stage'] = 'committing'
        # Origin authority completion cannot certify the child projection.
        # Clear it before publishing routes, including a seal-before-state crash.
        journal.fetch('projections').each_value do |projection|
          raise Error, 'fork manifest requirement is incomplete' unless projection['manifest']
          %w[authority recovery terminal].each { |kind| projection[kind] = false }
        end
        atomic_private_file(journal_path, JSON.generate(journal))
        unless sealed
          participants = rows.map do |p|
            k = p['current']['key']; prior = state.fetch('bindings').fetch(k['slug']).fetch('conversations').fetch(k['originalThreadId'])
            row = {'key' => k, 'oldThreadId' => p['sourceThreadId'], 'newThreadId' => p['childThreadId'],
              'oldProvider' => p['current']['provider'], 'newProvider' => journal['selection']['provider']}
            row.merge!('previousOperationId' => prior['operationId'], 'previousEvidenceDigest' => prior['evidenceDigest']) if prior['operationId']
            row
          end
          sealed = JSON.generate('schema' => source.fetch('schema'), 'operationId' => operation, 'workspace' => source['workspace'], 'root' => source['root'], 'socket' => source['socket'],
            'previousBindingRevision' => state.fetch('bindingRevision'), 'committedBindingRevision' => state.fetch('bindingRevision') + 1,
            'snapshotDigest' => digest, 'participants' => participants)
          # The request mutex and durable committing fence exclude all binding
          # writers. Existing sealed bytes are never rewritten on recovery.
          atomic_private_file(seal_path, sealed)
        end
        currents, updates = provider_fork_commit_inputs(source, rows)
        candidate = ProviderBindings.prepare_binding_commit(state, expected_revision: state.fetch('bindingRevision'), participants: currents,
          updates: updates, selection: journal.fetch('selection'), evidence: sealed, catalog: provider_catalog.fetch('catalog'))
        candidate['operation']['stage'] = 'restoring-terminals'
        provider_write_state(entry, candidate) # The sole collective route write.
        journal['stage'] = 'restoring-terminals'
        atomic_private_file(journal_path, JSON.generate(journal))
        candidate
      end
    end

    def provider_fork_selection_applied?(state, selection)
      provider = selection.fetch('provider')
      case selection.fetch('scope')
      when 'worker'
        key = selection.fetch('worker')
        selection['inherit'] ? !ProviderBindings.worker_override(state, key) && ProviderBindings.session_provider(state, key) == provider :
          ProviderBindings.worker_override(state, key) == provider
      when 'workspace'
        state['active'] == provider
      when 'session'
        selected = selection['inherit'] ? !state.fetch('sessions', {}).key?(selection['session']) && state['active'] == provider :
          state.dig('sessions', selection['session']) == {'rootThreadId' => state['operation']['roots'][selection['session']], 'provider' => provider}
        selected && state.fetch('workers', {}).values.none? { |w| w['key']['slug'] == selection['session'] && w['key']['rootThreadId'] == state['operation']['roots'][selection['session']] }
      else
        false
      end
    end

    def provider_fork_commit_inputs(source, rows)
      return [rows.map { |p| p['current'] }, rows.map { |p| {'key' => p['current']['key'], 'threadId' => p['childThreadId'], 'provider' => source['selection']['provider']} }] unless source['strategy'] == 'fork-v2'
      targets = source.fetch('participants') + source.fetch('unchanged', [])
      currents, updates = [], []
      targets.each do |p|
        current = JSON.parse(JSON.generate(p.fetch('current')))
        key = current.fetch('key')
        current['bindingRequired'] = true
        current['expectedRevision'] = source.fetch('state').fetch('bindings').fetch(key['slug']).fetch('revision')
        row = rows.find { |r| r['current']['key'] == key }
        currents << current
        updates << {'key' => key, 'threadId' => row ? row.fetch('childThreadId') : p.fetch('thread').fetch('id'), 'provider' => source['selection']['provider']}
      end
      [currents, updates]
    end

    def provider_fork_worker_ownership(entry, operation)
      with_current_generation_lock(mode: File::LOCK_SH) do
        require_no_foreign_maintenance!
        directory = provider_directory(entry)
        File.open(File.join(directory, 'fork-worker.lock'), File::RDWR | File::CREAT, 0o600) do |worker|
          raise Error, 'fork worker is already owned' unless worker.flock(File::LOCK_EX | File::LOCK_NB)
          admission = File.open(File.join(directory, 'creation-admission.lock'), File::RDWR | File::CREAT, 0o600) unless operation['session']
          begin
            raise Error, 'session creation is still admitted' if admission && !admission.flock(File::LOCK_EX | File::LOCK_NB)
            # Never hold request.lock across the Go lock owner or native work.
            yield
          ensure
            admission&.close
          end
        end
      end
    end

    def provider_fork_selection_only(entry, operation, selection, participants)
      require_current_package_generation!
      require_no_foreign_maintenance!
      provider_locked(entry) do
        state, = provider_fork_state(entry)
        provider_fork_binding_write_allowed!(state)
        b = ProviderBindings
        b.shape!(selection, b::SELECTION_CHANGE)
        catalog = provider_catalog
        raise Error, 'selection-only operation changed' unless operation['id'].is_a?(String) && operation['id'].match?(PROVIDER_OPERATION_ID) &&
          operation['target'] == selection['provider'] && operation['catalogDigest'] == catalog['digest']
        receipt = {'target' => selection['provider'], 'catalogDigest' => catalog['digest']}
        receipt['session'] = selection['session'] if selection['session']
        receipt['inherit'] = true if selection['inherit']
        if (old = state.fetch('receipts', {})[operation['id']])
          raise Error, 'selection-only UUID reused with another scope' unless old == receipt
          return state if state.dig('operation', 'id') == operation['id'] && state.dig('operation', 'phase') == 'applied'
          raise Error, 'selection-only pending operation changed' unless state.dig('operation', 'id') == operation['id'] && state.dig('operation', 'phase') == 'waiting' && participants.empty? && state.dig('operation', 'sessions') == []
        elsif %w[waiting applying recovery-required].include?(state.dig('operation', 'phase'))
          raise Error, 'another provider operation is unfinished'
        end
        if participants.empty?
          raise Error, 'empty selection requires workspace-default scope' unless selection['scope'] == 'workspace' && !selection.key?('session') && !selection['inherit']
          raise Error, 'selection provider unavailable' unless catalog['catalog']['providers'].any? { |p| p['id'] == selection['provider'] }
          candidate = Marshal.load(Marshal.dump(state))
          candidate['active'] = selection['provider']
          if candidate['schema'] == 4
            raise Error, 'binding revision exhausted' unless candidate['bindingRevision'] < b::UINT64_MAX
            candidate['bindingRevision'] += 1
          end
        else
          updates = participants.map do |current|
            r = b.resolve_current(state, current)
            raise Error, 'selection-only operation changes effective provider' unless r['provider'] == selection['provider']
            {'key' => current['key'], 'threadId' => r['threadId'], 'provider' => r['provider']}
          end
          candidate = b.prepare_binding_commit(state, expected_revision: state.fetch('bindingRevision', 0), participants: participants,
            updates: updates, selection: selection, catalog: catalog['catalog'])
        end
        raise Error, 'provider receipt retention exhausted' if state.fetch('receipts', {}).length >= 2048
        candidate['receipts'] ||= {}
        candidate['receipts'][operation['id']] = receipt
        candidate['operation'] = operation.slice('id', 'target', 'catalogDigest', 'createdAt', 'updatedAt').merge('phase' => 'applied', 'blockers' => [])
        b.validate_bindings(candidate, catalog: catalog['catalog'])
        provider_write_state(entry, candidate)
        candidate
      end
    end

    def provider_fork_control(entry, operation)
      path = File.join(provider_directory(entry), "#{operation}.control.json")
      return {} unless File.exist?(path)
      control = ProviderBindings.parse(read_private_json_file!(path, 'fork control', maximum: 4096), 4096,
        {'operation' => String, 'cancelRequested?' => :bool, 'dismissed?' => :bool})
      raise Error, 'fork control ownership changed' unless control['operation'] == operation
      control
    end

    # The same reserve action has one explicit first-intent step. A replay is
    # never dispatch permission, even if the earlier acknowledgement was lost.
    def provider_fork_first_intent(entry, operation, path, digest)
      require_current_package_generation!
      require_no_foreign_maintenance!
      source, = provider_fork_proof(entry, operation, path, digest)
      provider_locked(entry) do
        state, = provider_fork_state(entry)
        journal, journal_path = provider_fork_journal(entry, operation, source, digest)
        provider_fork_operation!(state, source)
        raise Error, 'fork intent is already unknown; do not repeat it' unless journal['stage'] == 'preparing' && journal['participants'].all? { |p| p['state'] == 'not-attempted' }
        raise ProviderCanceled if provider_fork_control(entry, operation)['cancelRequested'] || state.dig('operation', 'phase') == 'canceled'
        raise Error, 'fork preparing fence changed' unless state.dig('operation', 'id') == operation && state.dig('operation', 'phase') == 'applying' && state.dig('operation', 'stage') == 'preparing'
        raise Error, 'fork origin projections are incomplete' unless journal['projections'].values.all? { |p| p['manifest'] && p['authority'] }
        journal['participants'].each { |p| ProviderBindings.resolve_current(state, p['current']) }
        journal['stage'], journal['participants'].first['state'] = 'forking', 'intent'
        atomic_private_file(journal_path, JSON.generate(journal)) # Cancellation observes this cutoff first.
        state['operation']['stage'] = 'forking'
        provider_write_state(entry, state)
        journal
      end
    end

    def provider_fork_cancel(entry, operation, path, digest)
      source, = provider_fork_proof(entry, operation, path, digest)
      provider_locked(entry) do
        state, = provider_fork_state(entry)
        journal, = provider_fork_journal(entry, operation, source, digest)
        provider_fork_operation!(state, source)
        raise Error, 'fork has crossed its native intent cutoff' unless state.dig('operation', 'id') == operation &&
          journal['participants'].all? { |p| p['state'] == 'not-attempted' }
        atomic_private_file(File.join(provider_directory(entry), "#{operation}.control.json"), JSON.generate('operation' => operation, 'cancelRequested' => true))
        ready = journal['projections'].values.all? { |p| p['manifest'] && p['authority'] }
        provider_finish(state, ready ? 'canceled' : 'recovery-required', ready ? 'Provider switch canceled.' : 'Finish the original origin projections before reopening the canceled scope.')
        provider_write_state(entry, state)
      end
    end

    # Projectors retain the original operation and publish progress only after
    # the owning effect has completed outside the request mutex.
    def provider_fork_project(entry, operation, path, digest, slug, kind)
      source, = provider_fork_proof(entry, operation, path, digest)
      before_commit = nil
      check = lambda do |state, journal|
        provider_fork_operation!(state, source)
        raise Error, 'fork projection scope changed' unless journal['sessions'].include?(slug) && %w[manifest authority recovery terminal].include?(kind)
        before_commit = journal['stage'] == 'preparing'
        if before_commit
          raise Error, 'origin projection follows native intent' unless %w[manifest authority].include?(kind) && journal['participants'].all? { |p| p['state'] == 'not-attempted' }
          journal['participants'].each { |p| ProviderBindings.resolve_current(state, p['current']) }
        else
          raise Error, 'terminal projection precedes collective commit' unless journal['stage'] == 'restoring-terminals' && state.dig('operation', 'stage') == 'restoring-terminals'
          sealed = read_private_json_file!(path + '.evidence', 'sealed fork evidence', maximum: ProviderBindings::EVIDENCE_LIMIT)
          seal_digest = Digest::SHA256.hexdigest(sealed)
          seal = ProviderBindings.decode_evidence(state, sealed, operation, seal_digest)
          journal['participants'].each do |p|
            k = p['current']['key']; binding = state.dig('bindings', k['slug'])
            current = binding && binding['conversations'][k['originalThreadId']]
            raise Error, 'committed fork target changed' unless current && binding.values_at('rootThreadId', 'incarnation') == k.values_at('rootThreadId', 'incarnation') &&
              binding['revision'] == seal['committedBindingRevision'] &&
              current.values_at('threadId', 'provider', 'operationId', 'evidenceDigest') == [p['childThreadId'], journal['selection']['provider'], operation, seal_digest]
          end
        end
        prior = {'authority' => 'manifest', 'recovery' => 'authority', 'terminal' => 'recovery'}[kind]
        raise Error, 'fork projection order changed' if prior && !journal['projections'][slug][prior]
        journal['sessions'].to_h { |session| [session, state.fetch('bindings').fetch(session)] }
      end
      frozen = provider_locked(entry) do
        state, = provider_fork_state(entry)
        journal, = provider_fork_journal(entry, operation, source, digest)
        check.call(state, journal)
      end
      # The existing runtime/team owner excludes affected mutations. Never keep
      # the request mutex around a terminal or filesystem projection effect.
      yield
      provider_locked(entry) do
        state, = provider_fork_state(entry)
        journal, journal_path = provider_fork_journal(entry, operation, source, digest)
        raise Error, 'fork projection binding changed' unless check.call(state, journal) == frozen
        journal['projections'][slug][kind] = true
        atomic_private_file(journal_path, JSON.generate(journal))
        if !before_commit && journal['projections'].values.all? { |row| row.values.all? }
          provider_finish(state, 'applied')
          provider_write_state(entry, state)
        end
      end
    rescue StandardError
      provider_locked(entry) do
        state, = provider_fork_state(entry)
        if state.dig('operation', 'id') == operation && state.dig('operation', 'stage') == 'restoring-terminals'
          provider_finish(state, 'recovery-required', 'Provider changed. Finish the original projection; terminal clients may need dev-session sync.')
          provider_write_state(entry, state)
        end
      end
      raise
    end

    def provider_scoped_cancelable?(operation)
      operation['phase'] == 'waiting' ||
        operation['strategy'] == 'scoped-v1' && operation['phase'] == 'applying' && %w[quiescing preparing].include?(operation['stage']) ||
        ProviderBindings.fork_strategy?(operation['strategy']) && %w[applying recovery-required].include?(operation['phase']) && operation['stage'] == 'preparing'
    end

    def provider_control(entry, action, argv)
      raise Error, 'provider control requires the exact operation UUID' unless argv.length == 1 && argv.first.match?(PROVIDER_OPERATION_ID)
      pending = nil
      with_current_generation_lock(mode: File::LOCK_SH) do
        require_no_foreign_maintenance!
        pending = provider_locked(entry) { provider_state(entry)['operation'] }
        if pending && action == 'cancel' && pending['id'] == argv.first && ProviderBindings.fork_strategy?(pending['strategy']) && pending['phase'] != 'waiting' && provider_scoped_cancelable?(pending)
          path = pending.fetch('snapshot')
          raw = read_private_json_file!(path, 'fork source proof', maximum: nil)
          provider_fork_cancel(entry, pending.fetch('id'), path, Digest::SHA256.hexdigest(raw))
          next
        end
        provider_locked(entry) do
          state = provider_state(entry)
          operation = state['operation']
          raise Error, 'provider operation identity changed' unless operation && operation['id'] == argv.first
          if action == 'dismiss'
            raise Error, 'an unfinished provider switch cannot be dismissed' unless %w[failed canceled applied].include?(operation['phase'])
            operation['dismissed'] = true
          elsif operation['phase'] == 'waiting'
            provider_finish(state, 'canceled', 'Provider switch canceled.')
          elsif operation['phase'] == 'canceled'
            # An exact cancellation retry is idempotent.
          elsif operation['strategy'] == 'scoped-v1' && provider_scoped_cancelable?(operation)
            operation['cancelRequested'] = true
          else
            raise Error, 'provider preparation has ended; inspect its result or recovery action'
          end
          provider_write_state(entry, state)
        end
      end
      provider_fork_restore_canceled(entry, pending) if pending && ProviderBindings.fork_strategy?(pending['strategy'])
      @out.puts JSON.generate(provider_public_status(entry))
    end

    def provider_scoped_check_cancel!(entry, operation)
      current = provider_locked(entry) { provider_state(entry).fetch('operation') }
      raise Error, 'scoped provider operation identity changed' unless current['id'] == operation['id']
      raise ProviderCanceled if current['cancelRequested'] || current['phase'] == 'canceled'
    end

    # This short transaction is the cancellation cutoff. It precedes the first
    # native close and shares the request mutex with cancellation admission.
    def provider_scoped_begin_switch!(entry, state)
      provider_locked(entry) do
        current = provider_state(entry)
        operation = current.fetch('operation')
        raise Error, 'scoped provider operation identity changed' unless operation['id'] == state.dig('operation', 'id')
        raise ProviderCanceled if operation['cancelRequested']
        raise Error, 'provider preparation state changed' unless operation['phase'] == 'applying' && operation['stage'] == 'preparing'
        state.fetch('operation')['stage'] = 'switching'
        current['operation'] = state.fetch('operation')
        provider_write_state(entry, current)
        state.replace(current)
      end
    end

    def provider_thread_identity?(value)
      value.is_a?(String) && !value.empty? && value.bytesize <= 512 && !value.match?(/[\x00-\x20\x7f]/)
    end

    def validate_scoped_provider_operation!(state)
      operation = state.fetch('operation')
      sessions, roots = operation.values_at('sessions', 'roots')
      unless state['schema'] == 2 && operation['strategy'] == 'scoped-v1' &&
             %w[accepted waiting-creation waiting-package quiescing preparing switching resuming restoring-terminals].include?(operation['stage']) &&
             operation['target'].is_a?(String) && operation['target'].match?(PROVIDER_ID) &&
             operation['catalogDigest'].is_a?(String) && operation['catalogDigest'].match?(SHA256_HEX) &&
             %w[cancelRequested dismissed].all? { |key| !operation.key?(key) || [true, false].include?(operation[key]) } &&
             sessions.is_a?(Array) && sessions.length <= 4096 && sessions.uniq == sessions &&
             sessions.all? { |slug| slug.is_a?(String) && slug.match?(PROVIDER_ID) } &&
             roots.is_a?(Hash) && roots.keys.sort == sessions.sort && roots.values.all? { |root| provider_thread_identity?(root) } &&
             (!operation['session'] || sessions == [operation['session']]) &&
             (!operation.key?('inherit') || [true, false].include?(operation['inherit']) && (!operation['inherit'] || operation['session'])) &&
             (!%w[applying recovery-required].include?(operation['phase']) || %w[quiescing preparing switching resuming restoring-terminals].include?(operation['stage']))
        raise Error, 'invalid scoped provider operation'
      end
    end

    def provider_command(argv)
      action, name = argv.first(2)
      return legacy_provider_command(argv) unless %w[request native-args bind-creation bind-root recover models cancel dismiss fork-reserve fork-commit].include?(action)

      argv = argv.drop(2)
      entry = registry.find(name.to_s)
      raise Error, 'provider operation requires a registered workspace' unless entry
      return provider_fork_write_command(entry, action, argv) if %w[fork-reserve fork-commit].include?(action)
      return provider_control(entry, action, argv) if %w[cancel dismiss].include?(action)
      if action == 'models'
        raise Error, 'provider models requires a catalog provider ID and optional --include-hidden' unless argv.length == 1 || argv.length == 2 && argv.last == '--include-hidden'
        target = argv.first
        include_hidden = argv.last == '--include-hidden'
        raise Error, 'model provider is unavailable' unless provider_catalog.fetch('catalog').fetch('providers').any? { |p| p.fetch('id') == target }
        with_current_generation_lock(mode: File::LOCK_SH) do
          provider_private_server(entry, target, process_group: false) do |socket|
            models = provider_helper(entry, 'models', socket:, include_hidden:)
            @out.puts JSON.generate(models)
          end
        end
        return
      end
      if action == 'native-args'
        raise Error, 'provider native-args takes an optional session slug' unless argv.length <= 1
        require_current_package_generation!
        selected = argv.empty? ? nil : provider_session_selection(entry, provider_state(entry), argv.first)
        @out.puts JSON.generate('argv' => provider_argv(entry, selected:))
        return
      end
      return provider_bind_creation(entry, argv) if action == 'bind-creation'
      return provider_bind_root(entry, argv) if action == 'bind-root'
      if action == 'recover'
        raise Error, 'provider recovery takes an optional exact operation UUID' unless argv.empty? || argv.length == 1 && argv.first.match?(PROVIDER_OPERATION_ID)
        with_current_generation_lock(mode: File::LOCK_SH) do
          require_no_foreign_maintenance!
          provider_locked(entry) do
            state = provider_state(entry)
            raise Error, 'provider recovery operation identity changed' if argv.first && state.dig('operation', 'id') != argv.first
            if state.dig('operation', 'strategy') == 'scoped-v1' && state.dig('operation', 'phase') == 'recovery-required'
              state.fetch('operation')['phase'] = 'applying'
              provider_write_state(entry, state)
            elsif ProviderBindings.fork_strategy?(state.dig('operation', 'strategy')) && state.dig('operation', 'phase') == 'recovery-required' && state.dig('operation', 'stage') == 'preparing'
              operation = state.fetch('operation')
              path = operation.fetch('snapshot')
              raw = read_private_json_file!(path, 'fork source proof', maximum: nil)
              source, = provider_fork_proof(entry, operation.fetch('id'), path, Digest::SHA256.hexdigest(raw))
              provider_fork_operation!(state, source)
              journal, = provider_fork_journal(entry, operation.fetch('id'), source, Digest::SHA256.hexdigest(raw))
              raise Error, 'fork preparation has native intent; retain its unknown outcome' unless journal['participants'].all? { |p| p['state'] == 'not-attempted' }
              state.fetch('operation')['phase'] = 'applying' # Keeps the reserved fence while repairing the original projections.
              provider_write_state(entry, state)
            end
          end
          system! 'systemctl', '--user', 'start', provider_worker_unit(entry)
        end
        return
      end

      options = provider_worker_request_options(argv)
      target, identity, slug, inherit = options.values_at('target', 'id', 'session', 'inherit')
      provider_request_checkpoint('begin')
      with_current_generation_lock(mode: File::LOCK_SH | File::LOCK_NB) do
        require_no_foreign_maintenance!
        catalog = provider_catalog
        raise Error, 'provider is unavailable' unless catalog.fetch('catalog').fetch('providers').any? { |p| p.fetch('id') == target }
        provider_request_checkpoint('request_lock_wait')
        provider_locked(entry) do
          provider_request_checkpoint('request_lock_acquired')
          state = provider_state(entry, catalog)
          receipts = state['receipts'] ||= {}
          worker = options['member'] && provider_worker_key(entry, state, slug, options['member'])
          raise Error, 'worker original identity changed' if worker && ProviderBindings.worker_selection_id(worker) != options['workerIdentity']
          receipt = {'target' => target, 'catalogDigest' => catalog.fetch('digest')}
          receipt['session'] = slug if slug
          receipt['inherit'] = true if inherit
          receipt['worker'] = worker if worker
          receipt.merge!(options.slice('expectedRevision', 'model', 'reasoningEffort', 'sourceModel', 'sourceReasoningEffort', 'automatic'))
          if (saved = receipts[identity])
            receipt['catalogDigest'] = saved['catalogDigest'] # A retained request keeps its original catalog interpretation.
            raise Error, 'provider request UUID has a different target or scope' unless saved == receipt
          else
            if %w[waiting applying recovery-required].include?(state.dig('operation', 'phase'))
              raise Error, 'another provider request is pending; inspect its progress or cancel it'
            end
            sessions = slug ? provider_scoped_sessions(entry, state, slug) : {}
            inherited = worker ? ProviderBindings.session_provider(state, worker) : state['active']
            raise Error, 'provider default changed; refresh before selecting it' if inherit && target != inherited
            raise Error, 'worker selection revision changed' if worker && options['expectedRevision'] != state.fetch('bindingRevision', 0)
            raise Error, 'provider request retention limit reached' if receipts.length >= 2048
            state['schema'] = 2 if state['schema'] == 1
            receipts[identity] = receipt
            now = Time.now.utc.iso8601
            state['operation'] = {
              'id' => identity, 'target' => target, 'catalogDigest' => catalog.fetch('digest'),
              'phase' => 'waiting', 'strategy' => (worker || state['schema'] == 4 || receipts.values.any? { |r| r['worker'] } ? 'fork-v2' : 'fork-v1'), 'session' => slug,
              'sessions' => sessions.keys.sort, 'stage' => 'accepted', 'blockers' => [],
              'roots' => sessions,
              'createdAt' => now, 'updatedAt' => now
            }.compact
            state['operation']['inherit'] = true if inherit
            state['operation']['worker'] = worker if worker
            state['operation'].merge!(options.slice('expectedRevision', 'model', 'reasoningEffort', 'sourceModel', 'sourceReasoningEffort', 'automatic'))
            current = slug ? provider_session_selection(entry, state, slug) : state.fetch('active')
            if current == target && state['operation']['strategy'] == 'fork-v1'
              if slug
                state['sessions'] ||= {}
                if inherit
                  state['sessions'].delete(slug)
                else
                  state['sessions'][slug] = {'provider' => target, 'rootThreadId' => sessions.fetch(slug)}
                end
              end
              state['operation'] = state['operation'].slice('id', 'target', 'catalogDigest', 'createdAt', 'updatedAt').merge('phase' => 'applied', 'blockers' => [])
              provider_finish(state, 'applied')
            end
            provider_write_state(entry, state)
          end
        end
        provider_request_checkpoint('service_start_wait')
        system! 'systemctl', '--user', 'enable', '--no-reload', '--now', provider_worker_unit(entry)
        provider_request_checkpoint('service_start_complete')
      end
      provider_request_checkpoint('status_output')
      @out.puts JSON.generate(provider_public_status(entry))
      provider_request_checkpoint('complete')
    end

    def provider_request_checkpoint(stage)
      # Retain completed source boundaries even when the next call never returns.
      @err.write("workspace-host: provider_request stage=#{stage}\n")
      @err.flush
    end

    def provider_worker_request_options(argv)
      target, identity = argv.shift(2)
      raise Error, 'invalid provider operation UUID' unless identity.is_a?(String) && identity.match?(PROVIDER_OPERATION_ID)
      result = {'target' => target, 'id' => identity, 'inherit' => false}
      names = {'--session' => 'session', '--worker' => 'member', '--worker-identity' => 'workerIdentity', '--expected-revision' => 'expectedRevision', '--model' => 'model',
        '--reasoning-effort' => 'reasoningEffort', '--source-model' => 'sourceModel', '--source-reasoning-effort' => 'sourceReasoningEffort',
        '--retry-transition' => 'transitionId', '--source-failed-turn' => 'failedTurnId', '--source-proof-digest' => 'proofDigest', '--retry-epoch' => 'retryEpoch'}
      until argv.empty?
        option = argv.shift
        if option == '--inherit'
          raise Error, 'duplicate provider inheritance flag' if result['inherit']
          result['inherit'] = true
          next
        end
        key = names[option]
        raise Error, 'invalid or duplicate provider request option' unless key && !result.key?(key) && !argv.empty?
        result[key] = argv.shift
      end
      raise Error, 'invalid provider session scope' if result['session'] && !ProviderBindings.id?(result['session'])
      if result['member']
        raise Error, 'invalid provider worker scope' unless result['session'] && ProviderBindings.id?(result['member']) && result.key?('expectedRevision') &&
          result['sourceModel'] && result['sourceReasoningEffort'] && ProviderBindings.digest?(result['workerIdentity'])
      elsif (result.keys & %w[workerIdentity expectedRevision model reasoningEffort sourceModel sourceReasoningEffort transitionId failedTurnId proofDigest retryEpoch]).any?
        raise Error, 'provider settings and preconditions require one worker'
      end
      raise Error, 'provider inheritance requires a session' if result['inherit'] && !result['session']
      %w[model reasoningEffort sourceModel sourceReasoningEffort].each do |key|
        raise Error, 'invalid provider worker setting' if result.key?(key) && !ProviderBindings.thread?(result[key])
      end
      %w[expectedRevision retryEpoch].each do |key|
        next unless result.key?(key)
        raw = result[key]
        raise Error, 'invalid provider revision' unless raw.match?(/\A(?:0|[1-9][0-9]*)\z/) && raw.to_i <= ProviderBindings::UINT64_MAX
        result[key] = raw.to_i
      end
      guard_keys = %w[transitionId failedTurnId proofDigest retryEpoch]
      unless (guard_keys & result.keys).empty?
        guard = result.slice(*guard_keys)
        raise Error, 'invalid automatic provider guard' unless guard.keys.sort == guard_keys.sort && guard['transitionId'] == identity &&
          ProviderBindings.thread?(guard['failedTurnId']) && ProviderBindings.digest?(guard['proofDigest']) && guard['retryEpoch'].positive?
        result['automatic'] = guard
        guard_keys.each { |key| result.delete(key) }
      end
      result
    end

    def provider_worker_key(entry, state, slug, member)
      load_archive_recovery_executor!
      runner = DevSession::Runner.new(workspace: entry.fetch('root'), authority_dir: instance_runtime(entry).fetch(:authority),
        codex_socket: instance_runtime(entry).fetch(:codex), host_profile: @profile, env: @env.to_h, require_runtime: false)
      manifest = runner.send(:load_portal_manifest, File.join(entry.fetch('root'), 'work', slug, 'portal.yml'), required: true)
      authority = runner.send(:load_session_authority, slug, required: true)
      root = manifest.dig('codex', 'thread_id')
      raise Error, 'worker provider origin is unavailable' unless root && manifest.dig('codex', 'socket_path') == state['socket'] &&
        authority.values_at('state', 'codex_thread_id', 'codex_socket_path') == ['ready', root, state['socket']]
      original = root
      unless member == 'lead'
        bytes = read_private_json_file!(runner.send(:direct_team_state_path, slug), 'provider worker roster', maximum: 256 * 1024)
        roster = JSON.parse(bytes, object_class: ProviderBindings::UniqueObject)
        matches = roster.fetch('members').select { |m| m['address'] == member }
        row = matches.first
        raise Error, 'provider worker is no longer retained' unless roster.values_at('workspace', 'slug', 'rootThreadId') == [entry.fetch('root'), slug, root] &&
          matches.length == 1 && row['state'] == 'ready' && !row['retireIntent'] && !row['removedAt']
        original = row.fetch('threadId')
      end
      key = {'workspace' => entry.fetch('root'), 'slug' => slug, 'incarnation' => authority.fetch('tmux_identity'), 'rootThreadId' => root,
        'member' => member, 'originalThreadId' => original}
      raise Error, 'provider worker identity is invalid' unless ProviderBindings.key?(key)
      key
    end

    def provider_scoped_sessions(entry, state, selected_slug)
      sessions = {}
      paths = selected_slug ? [File.join(entry.fetch('root'), 'work', selected_slug, 'portal.yml')] : Dir[File.join(entry.fetch('root'), 'work', '*', 'portal.yml')].sort
      paths.each do |path|
        slug = File.basename(File.dirname(path))
        next if selected_slug && slug != selected_slug
        manifest = read_portal_manifest(path)
        root = manifest.dig('codex', 'thread_id')
        next unless root && manifest.dig('codex', 'socket_path') == instance_runtime(entry).fetch(:codex)
        selection = state.fetch('sessions', {})[slug]
        next if !selected_slug && selection && selection['rootThreadId'] == root
        if !selected_slug && selection && selection['creationId'] && manifest.dig('creation', 'state') == 'creating'
          journal = provider_creation_journal(entry, slug)
          next if journal['state'] == 'creating' && journal['tmux_identity'] == selection['creationId']
        end
        sessions[slug] = root
      end
      raise Error, 'selected session has no retained Codex thread' if selected_slug && sessions.empty?
      sessions
    end

    def provider_session_selection(entry, state, slug)
      raise Error, 'invalid provider session slug' unless slug.match?(PROVIDER_ID)
      manifest = read_portal_manifest(File.join(entry.fetch('root'), 'work', slug, 'portal.yml'))
      if [6, 7].include?(manifest['schema']) || manifest.dig('codex', 'binding_schema')
        root = manifest.dig('codex', 'thread_id')
        binding = state.fetch('bindings', {})[slug]
        raise Error, 'marked provider selection has no exact binding' unless [6, 7].include?(manifest['schema']) && manifest.dig('codex', 'binding_schema') == manifest['schema'] - 3 &&
          manifest.dig('codex', 'socket_path') == instance_runtime(entry).fetch(:codex) && binding && binding['rootThreadId'] == root
        selection = state.fetch('sessions', {})[slug]
        effective = selection && selection['rootThreadId'] == root ? selection['provider'] : state.fetch('active')
        current = {'key' => {'workspace' => entry.fetch('root'), 'slug' => slug, 'incarnation' => binding.fetch('incarnation'),
          'rootThreadId' => root, 'member' => 'lead', 'originalThreadId' => root}, 'bindingRequired' => true,
          'expectedRevision' => binding.fetch('revision'), 'provider' => effective, 'socket' => instance_runtime(entry).fetch(:codex), 'eligible' => true}
        current['provider'] = ProviderBindings.worker_provider(state, current['key'])
        return ProviderBindings.resolve_current(state, current).fetch('provider')
      end
      selection = state.fetch('sessions', {})[slug]
      return state.fetch('active') unless selection
      return selection.fetch('provider') if selection['rootThreadId'] && selection['rootThreadId'] == manifest.dig('codex', 'thread_id')
      if selection['creationId'] && (journal = provider_creation_journal(entry, slug, required: false))
        return selection.fetch('provider') if journal['state'] == 'creating' && journal['tmux_identity'] == selection['creationId']
      end
      state.fetch('active')
    end

    # Forks have their own journal, but share the same provider incarnation.
    def provider_creation_journal(entry, slug, required: true)
      paths = %w[creation fork].map do |kind|
        File.join(entry.fetch('root'), 'worktrees', '.locks', "#{slug}.#{kind}.json")
      end.select { |path| File.exist?(path) }
      return nil if paths.empty? && !required
      raise Error, 'provider creation identity is unavailable or ambiguous' unless paths.length == 1

      journal = JSON.parse(read_private_json_file!(paths.first, 'provider creation identity', maximum: 64 * 1024))
      unless journal.is_a?(Hash) && journal['slug'] == slug && %w[creating ready].include?(journal['state']) &&
             journal['tmux_identity'].is_a?(String) && journal['tmux_identity'].match?(SHA256_HEX)
        raise Error, 'provider creation incarnation changed'
      end
      if paths.first.end_with?('.fork.json') &&
         !([1, 2].include?(journal['schema']) && (journal['schema'] == 1 || journal['provider'].is_a?(String) && journal['provider'].match?(PROVIDER_ID)))
        raise Error, 'invalid provider fork journal'
      end
      journal
    end

    # A dedicated creation writer may retain schema3 without opening the
    # ordinary reader. The exact selected package and journal remain owners.
    def provider_creation_state(entry, slug, journal)
      path = provider_state_path(entry)
      if File.exist?(path)
        marker = JSON.parse(read_private_json_file!(path, 'provider creation state', maximum: ProviderBindings::STATE_LIMIT), object_class: ProviderBindings::UniqueObject)
        if marker['schema'] >= 3 || marker.key?('bindings') || marker.key?('bindingRevision')
          expected = {'codexProviderBindingStateSchema' => 4, 'codexProviderForkTransitionPolicy' => 2, 'codexRuntimeAuthoritySchema' => 4}
          unless expected.all? { |key, value| RUNTIME_CONTRACT[key].is_a?(Integer) && RUNTIME_CONTRACT[key] == value }
            raise Error, 'provider creation binding consumers are unavailable'
          end
          require_current_package_generation!
          state, = provider_fork_state(entry)
          provider_fork_binding_write_allowed!(state)
          operation = state['operation']
          if operation && %w[applying recovery-required].include?(operation['phase'])
            selected = state.fetch('sessions', {})[slug]
            fenced = operation['strategy'] != 'scoped-v1' ||
              (operation['session'] ? operation['session'] == slug : !selected || !selected['rootThreadId'])
            raise Error, 'provider creation scope is fenced' if fenced
          end
          if (binding = state.fetch('bindings')[slug])
            manifest = read_portal_manifest(File.join(entry.fetch('root'), 'work', slug, 'portal.yml'))
            provider = journal['provider'] || state['active']
            unless binding['incarnation'] == journal['tmux_identity'] && binding['rootThreadId'] == manifest.dig('codex', 'thread_id') &&
                binding.fetch('conversations').fetch(binding.fetch('rootThreadId')).fetch('provider') == provider
              raise Error, 'provider creation cannot replace an existing binding'
            end
          end
          return state
        end
      end
      provider_state(entry)
    end

    # Called after the creation journal exists and before native creation. A
    # repeated call with no explicit selection retains the accepted incarnation.
    def provider_bind_creation(entry, argv)
      raise Error, 'provider bind-creation requires slug, incarnation and optional provider' unless [2, 3].include?(argv.length)
      slug, incarnation, selected = argv
      raise Error, 'invalid provider creation identity' unless slug.match?(PROVIDER_ID) && incarnation.match?(SHA256_HEX)
      with_current_generation_lock(mode: File::LOCK_SH) do
        require_no_foreign_maintenance!
        provider_locked(entry) do
          journal = provider_creation_journal(entry, slug)
          state = provider_creation_state(entry, slug, journal)
          raise Error, 'provider creation incarnation changed' unless journal['slug'] == slug && journal['tmux_identity'] == incarnation && journal['state'] == 'creating'
          raise Error, 'creation provider differs from its retained intent' if selected && selected != journal['provider']
          selected = journal['provider']
          old = state.fetch('sessions', {})[slug]
          if state['schema'] >= 3 && old && old['creationId'] != incarnation
            raise Error, 'provider creation cannot replace another selection incarnation'
          end
          return unless old || selected
          if old && old['creationId'] == incarnation
            raise Error, 'creation retry selected a different provider' if selected && old['provider'] != selected
            return
          end
          catalog = provider_catalog.fetch('catalog')
          if selected
            raise Error, 'creation provider is unavailable' unless catalog.fetch('providers').any? { |p| p.fetch('id') == selected }
          end
          state['schema'] = 2 unless state['schema'] >= 3
          state['sessions'] ||= {}
          state['sessions'].delete(slug)
          state['sessions'][slug] = {'provider' => selected, 'creationId' => incarnation} if selected
          ProviderBindings.validate_bindings(state, catalog: catalog) if state['schema'] >= 3
          provider_write_state(entry, state)
        end
      end
    end

    def provider_operation_view(entry, operation)
      view = operation.slice('id', 'target', 'phase', 'blockers', 'message', 'stage', 'session', 'sessions', 'createdAt', 'updatedAt', 'cancelRequested', 'dismissed')
      view['blockers'] = [] if ProviderBindings.fork_strategy?(operation['strategy']) && operation['phase'] == 'applying'
      view['canCancel'] = provider_scoped_cancelable?(operation) && !operation['cancelRequested']
      view['finishedAt'] = operation['updatedAt'] if %w[applied failed canceled].include?(operation['phase'])
      if operation['strategy'] == 'scoped-v1'
        path = File.join(provider_directory(entry), "#{operation.fetch('id')}.snapshot.json.progress")
        if File.file?(path)
          progress = JSON.parse(read_private_json_file!(path, 'provider progress', maximum: 64 * 1024))
          view.merge!(progress.slice('stage', 'thread', 'threadLabel', 'completed', 'total', 'updatedAt', 'reason')) if progress['operation'] == operation['id']
        end
      end
      view
    end

    def provider_bind_root(entry, argv)
      return provider_bind_member(entry, argv) if argv.length == 4 && argv[2] == '--member-registration'
      raise Error, 'provider bind-root requires a slug and retained root ID' unless argv.length == 2
      slug, root = argv
      raise Error, 'invalid provider session slug' unless slug.match?(PROVIDER_ID)
      raise Error, 'invalid provider root thread' unless provider_thread_identity?(root)
      with_current_generation_lock(mode: File::LOCK_SH) do
        require_no_foreign_maintenance!
        provider_locked(entry) do
          journal = provider_creation_journal(entry, slug)
          state = provider_creation_state(entry, slug, journal)
          selection = state.fetch('sessions', {})[slug]
          return unless selection && selection['creationId']
          manifest = read_portal_manifest(File.join(entry.fetch('root'), 'work', slug, 'portal.yml'))
          raise Error, 'provider root has a different creation incarnation' unless journal['state'] == 'creating' && journal['tmux_identity'] == selection['creationId']
          if state['schema'] >= 3 && (selection['provider'] != journal['provider'] || selection['rootThreadId'] && selection['rootThreadId'] != root)
            raise Error, 'provider root differs from its accepted creation selection'
          end
          raise Error, 'provider root does not match its creation manifest' unless manifest.dig('codex', 'thread_id') == root && manifest.dig('codex', 'socket_path') == instance_runtime(entry).fetch(:codex)
          selection['rootThreadId'] = root
          ProviderBindings.validate_bindings(state, catalog: provider_catalog.fetch('catalog')) if state['schema'] >= 3
          provider_write_state(entry, state)
        end
      end
    end

    def provider_bind_member(entry, argv)
      unless RUNTIME_CONTRACT['codexProviderBindingStateSchema'] == 4 && RUNTIME_CONTRACT['codexProviderForkTransitionPolicy'] == 2 &&
          RUNTIME_CONTRACT['codexRuntimeAuthoritySchema'] == 4
        raise Error, 'member binding consumers are unavailable'
      end
      slug, root, _, digest = argv
      raise Error, 'invalid member registration identity' unless slug.match?(PROVIDER_ID) && provider_thread_identity?(root) && digest.match?(SHA256_HEX)
      bytes = @input.read(16 * 1024 + 1)
      raise Error, 'member registration digest changed' unless Digest::SHA256.hexdigest(bytes) == digest
      proof = ProviderBindings.parse(bytes, 16 * 1024, {
        'schema' => Integer, 'kind' => String, 'sourcePackage' => String, 'workspace' => String, 'root' => String, 'socket' => String,
        'key' => ProviderBindings::KEY, 'expectedRevision' => :uint, 'provider' => String, 'rosterRevision' => :uint,
        'rosterDigest' => String, 'projectId' => String
      })
      revision = with_current_generation_lock(mode: File::LOCK_SH) do
        require_current_package_generation!
        require_no_foreign_maintenance!
        provider_register_member(entry, slug, root, proof)
      end
      @out.puts JSON.generate('schema' => 1, 'kind' => 'member-origin', 'proofDigest' => digest, 'revision' => revision)
    end

    # The creation owner holds runtime SH then the team operation lock. Only
    # this host action writes provider state; it never reenters those locks.
    def provider_register_member(entry, slug, root, proof)
      key = proof.fetch('key')
      unless proof.values_at('schema', 'kind', 'sourcePackage', 'workspace', 'root', 'socket') ==
          [1, 'member-origin', preselection_session_package, entry.fetch('name'), entry.fetch('root'), instance_runtime(entry).fetch(:codex)] &&
          ProviderBindings.key?(key) && key.values_at('workspace', 'slug', 'rootThreadId') == [entry.fetch('root'), slug, root] &&
          key['member'] != 'lead' && ProviderBindings.digest?(proof['rosterDigest']) && proof['projectId'].match?(/\A[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\z/)
        raise Error, 'member registration source changed'
      end
      load_archive_recovery_executor!
      runner = DevSession::Runner.new(workspace: entry.fetch('root'), authority_dir: instance_runtime(entry).fetch(:authority),
        codex_socket: instance_runtime(entry).fetch(:codex), host_profile: @profile,
        env: @env.to_h.merge('DEV_WORKSPACES_STATE' => @state, 'DEV_WORKSPACE_NAME' => entry.fetch('name')), require_runtime: false)
      provider_locked(entry) do
        state, = provider_fork_state(entry)
        provider_fork_binding_write_allowed!(state)
        operation = state['operation']
        if operation && %w[applying recovery-required].include?(operation['phase']) &&
            (!operation['sessions'] || operation.fetch('sessions').include?(slug))
          raise Error, 'member registration is fenced by a provider operation'
        end
        binding = state.fetch('bindings').fetch(slug)
        raise Error, 'member registration binding changed' unless state['schema'] >= 3 &&
          binding.values_at('rootThreadId', 'incarnation') == key.values_at('rootThreadId', 'incarnation')
        selection = state.fetch('sessions', {})[slug]
        provider = selection && selection['rootThreadId'] == root ? selection['provider'] : state['active']
        raise Error, 'member registration provider changed' unless provider == proof['provider']
        manifest = runner.send(:load_portal_manifest, File.join(entry.fetch('root'), 'work', slug, 'portal.yml'), required: true)
        authority = runner.send(:load_session_authority, slug, required: true)
        active_root = binding.fetch('conversations').fetch(root).fetch('threadId')
        unless [6, 7].include?(manifest['schema']) && manifest.dig('codex', 'thread_id') == root && manifest.dig('codex', 'socket_path') == state['socket'] &&
            authority.values_at('schema', 'state', 'codex_thread_id', 'codex_active_thread_id', 'tmux_identity', 'codex_socket_path') ==
            [manifest.dig('codex','binding_schema'), 'ready', root, active_root, key['incarnation'], state['socket']] && authority.fetch('codex_binding_revision') <= binding.fetch('revision')
          raise Error, 'member registration manifest or authority changed'
        end
        roster_bytes = read_private_json_file!(runner.send(:direct_team_state_path, slug), 'member registration roster', maximum: 256 * 1024)
        raise Error, 'member registration roster digest changed' unless Digest::SHA256.hexdigest(roster_bytes) == proof['rosterDigest']
        roster = JSON.parse(roster_bytes, object_class: ProviderBindings::UniqueObject, create_additions: false)
        rows = roster.fetch('members').select { |row| row['address'] == key['member'] }
        member = rows.first
        unless roster.values_at('schema', 'workspace', 'slug', 'rootThreadId', 'revision') == [1, entry.fetch('root'), slug, root, proof['rosterRevision']] &&
            rows.length == 1 && member.values_at('threadId', 'projectId', 'state', 'createAttempted') == [key['originalThreadId'], proof['projectId'], 'creating', true] &&
            !member.key?('removedAt') && !member.key?('retireIntent')
          raise Error, 'member registration creating identity changed'
        end
        expected = {'member' => key['member'], 'threadId' => key['originalThreadId'], 'provider' => provider}
        raise Error, 'member registration revision changed' unless proof['expectedRevision'] == binding['revision']
        existing = binding.fetch('conversations')[key['originalThreadId']]
        if existing
          raise Error, 'member registration conflicts with an existing binding' unless existing == expected
        else
          raise Error, 'member registration revision or bootstrap changed' unless proof['expectedRevision'] == binding['revision'] &&
            authority['codex_binding_revision'] == binding['revision'] && !member['bootstrapAttempted']
          raise Error, 'binding revision exhausted' unless state.fetch('bindingRevision') < ProviderBindings::UINT64_MAX
          state['bindingRevision'] += 1
          binding['revision'] = state['bindingRevision']
          binding['conversations'][key['originalThreadId']] = expected
          ProviderBindings.validate_bindings(state, catalog: provider_catalog.fetch('catalog'))
          provider_write_state(entry, state)
        end
        runner.send(:project_provider_authority!, slug, binding, state.fetch('socket'))
        binding.fetch('revision')
      end
    end

    def provider_scoped_write_state(entry, state, selection: false, expected_phase: nil)
      provider_locked(entry) do
        current = provider_state(entry)
        raise Error, 'scoped provider operation identity changed' unless current.dig('operation', 'id') == state.dig('operation', 'id')
        return false if expected_phase && current.dig('operation', 'phase') != expected_phase
        state.fetch('operation')['cancelRequested'] = true if current.dig('operation', 'cancelRequested')
        current['operation'] = state.fetch('operation')
        if selection
          if state.dig('operation', 'session')
            slug = state.dig('operation', 'session')
            current['sessions'] ||= {}
            if state.dig('operation', 'inherit')
              current['sessions'].delete(slug)
            else
              current['sessions'][slug] = state.fetch('sessions').fetch(slug)
            end
          else
            current['active'] = state.fetch('active')
          end
        end
        provider_write_state(entry, current)
        state.replace(current)
        true
      end
    end

    def provider_scoped_helper(entry, action, snapshot, operation)
      args = ['codex-provider', action, '--workspace', entry.fetch('root'), '--state-root', @state,
              '--socket', instance_runtime(entry).fetch(:codex), '--host-profile', @profile,
              '--authority', instance_runtime(entry).fetch(:authority), '--snapshot', snapshot,
              '--target', operation.fetch('target'), '--operation', operation.fetch('id'),
              '--roots', JSON.generate(operation.fetch('roots')),
              '--sessions', operation.fetch('sessions').join(',')]
      output = capture_env!(codex_environment(entry), File.join(package_root, 'bin/workspace-portal'), *args)
      raise Error, 'scoped provider response exceeds bounds' if output.bytesize > 16 * 1024 * 1024
      JSON.parse(output)
    end

    def provider_scoped_progress(operation, snapshot, stage, thread: nil, completed: 0, total: 0, reason: nil)
      atomic_private_file(snapshot + '.progress', JSON.generate({'operation' => operation.fetch('id'), 'stage' => stage, 'thread' => thread, 'completed' => completed, 'total' => total, 'reason' => reason, 'updatedAt' => Time.now.utc.iso8601}.compact))
    end

    def provider_run_scoped(entry)
      directory = provider_directory(entry)
      File.open(File.join(directory, 'scoped-worker.lock'), File::RDWR | File::CREAT, 0o600) do |lock|
        return unless lock.flock(File::LOCK_EX | File::LOCK_NB)
        state = provider_state(entry)
        operation = state.fetch('operation')
        return unless operation['strategy'] == 'scoped-v1' && %w[waiting applying].include?(operation['phase'])
        snapshot = File.join(provider_directory(entry), "#{operation.fetch('id')}.snapshot.json")
        begin
          if operation['phase'] == 'waiting'
            # Creators hold a shared admission until their journal/root is
            # durable. Freeze inventory and publish the fence under EX so no
            # inherited creator can enter the gap between those two actions.
            admission = File.open(File.join(directory, 'creation-admission.lock'), File::RDWR | File::CREAT, 0o600) unless operation['session']
            if admission && !admission.flock(File::LOCK_EX | File::LOCK_NB)
              admission&.close
              operation['stage'] = 'waiting-creation'
              operation['blockers'] = ['A session creation is still running.']
              provider_scoped_write_state(entry, state, expected_phase: 'waiting')
              return
            end
            begin
            if !operation['session']
              pending = Dir[File.join(entry.fetch('root'), 'worktrees', '.locks', '*.{creation,fork}.json')].filter_map do |path|
                journal = JSON.parse(read_private_json_file!(path, 'provider pending creation', maximum: 64 * 1024))
                next journal.fetch('slug') if path.end_with?('.fork.json')
                slug = File.basename(path, '.creation.json')
                selection = state.fetch('sessions', {})[slug]
                slug if journal['state'] == 'creating' && !selection
              end
              unless pending.empty?
                operation['stage'] = 'waiting-creation'
                operation['blockers'] = pending.map { |slug| "#{slug}: initial conversation creation is still running" }
                provider_scoped_write_state(entry, state, expected_phase: 'waiting')
                return
              end
              roots = provider_scoped_sessions(entry, state, nil)
              operation['sessions'] = roots.keys
              operation['roots'] = roots
            elsif provider_scoped_sessions(entry, state, operation['session']) != operation.fetch('roots')
              provider_finish(state, 'failed', 'The selected session conversation changed. Select its provider again.')
              provider_scoped_write_state(entry, state, expected_phase: 'waiting')
              return
            end
            if provider_catalog.fetch('digest') != operation.fetch('catalogDigest')
              provider_finish(state, 'failed', 'Provider configuration changed. Select the provider again.')
              provider_scoped_write_state(entry, state, expected_phase: 'waiting')
              return
            end
            operation['phase'] = 'applying'
            operation['stage'] = 'quiescing'
            operation['snapshot'] = snapshot
            return unless provider_scoped_write_state(entry, state, expected_phase: 'waiting')
            ensure
              admission&.close
            end
          end
          terminal_path = snapshot + '.terminals'
          provider_scoped_check_cancel!(entry, operation) if %w[quiescing preparing].include?(operation['stage'])
          if operation['stage'] == 'quiescing'
            unless File.exist?(terminal_path)
              atomic_private_file(terminal_path, JSON.generate('schema' => 1, 'workspace' => entry.fetch('name'), 'root' => entry.fetch('root'), 'socket' => instance_runtime(entry).fetch(:codex), 'terminals' => []))
            end
            quiesce_sessions([entry], provider_terminal_snapshot: terminal_path, provider_slugs: operation.fetch('sessions')) do |slug, index, total|
              provider_scoped_check_cancel!(entry, operation)
              provider_scoped_progress(operation, snapshot, 'quiescing', thread: slug, completed: index, total:)
            end
            operation['stage'] = 'preparing'
            provider_scoped_write_state(entry, state)
          end
          if operation['stage'] == 'preparing'
            provider_scoped_check_cancel!(entry, operation)
            prepared = provider_scoped_helper(entry, 'scoped-prepare', snapshot, operation)
            provider_scoped_check_cancel!(entry, operation)
            prepared.fetch('threads').each { |thread| thread['environment'] = provider_thread_environment(entry, thread.fetch('slug'), thread['memberAddress']) }
            atomic_private_file(snapshot, JSON.generate(prepared))
            provider_scoped_progress(operation, snapshot, 'starting-provider-check')
            # Native model discovery is daemon-configured. A read-only private
            # server probes the target without changing the shared daemon.
            provider_private_server(entry, operation.fetch('target')) do |socket|
              provider_helper(entry, 'preflight', snapshot:, target: operation.fetch('target'), socket:)
            end
            provider_scoped_begin_switch!(entry, state)
          end
          if %w[switching resuming].include?(operation['stage'])
            provider_scoped_helper(entry, 'scoped-switch', snapshot, operation)
            if operation['stage'] == 'switching'
              if operation['session']
                roots = provider_scoped_sessions(entry, state, operation.fetch('session'))
                state['sessions'] ||= {}
                state['sessions'][operation.fetch('session')] = {'provider' => operation.fetch('target'), 'rootThreadId' => roots.fetch(operation.fetch('session'))}
              else
                state['active'] = operation.fetch('target')
              end
              operation['stage'] = 'resuming'
              provider_scoped_write_state(entry, state, selection: true)
            end
            provider_scoped_helper(entry, 'scoped-continue', snapshot, operation)
            operation['stage'] = 'restoring-terminals'
            operation['message'] = 'Provider changed. Restoring terminal clients.'
            provider_scoped_write_state(entry, state)
          end
          raise Error, 'scoped provider restoration has an invalid stage' unless operation['stage'] == 'restoring-terminals'
          begin
            provider_restore_terminals(entry, snapshot) do |slug, index, total|
              provider_scoped_progress(operation, snapshot, 'restoring-terminals', thread: slug, completed: index, total:)
            end
            operation.delete('message')
          rescue StandardError
            operation['message'] = 'Provider changed. Some terminal clients need dev-session sync.'
          end
          atomic_private_file(File.join(provider_directory(entry), "#{operation.fetch('id')}.watch.json"), JSON.generate('schema' => 1, 'operation' => operation.fetch('id'), 'workspace' => entry.fetch('root'), 'socket' => instance_runtime(entry).fetch(:codex)))
          provider_finish(state, 'applied')
          provider_scoped_write_state(entry, state)
        rescue StandardError => error
          canceled = error.is_a?(ProviderCanceled)
          if %w[quiescing preparing].include?(operation['stage']) && !canceled
            current = provider_locked(entry) { provider_state(entry).fetch('operation') }
            canceled = current['id'] == operation['id'] && current['cancelRequested']
          end
          if canceled
            message = 'Provider switch canceled.'
            provider_scoped_progress(operation, snapshot, 'restoring-terminals')
            begin
              provider_restore_terminals(entry, snapshot)
            rescue StandardError
              message += ' Some terminal clients need dev-session sync.'
            end
            provider_finish(state, 'canceled', message)
            provider_scoped_progress(operation, snapshot, 'canceled')
            provider_scoped_write_state(entry, state)
            return
          end
          diagnostic = {started: Process.clock_gettime(Process::CLOCK_MONOTONIC), step: 'scoped-transition'}
          provider_failure_diagnostic(operation, 'forward', diagnostic, error)
          # No silent compensation. The journal retains exact native progress
          # and a retry completes the accepted target without touching others.
          if %w[quiescing preparing].include?(operation['stage'])
            provider_finish(state, 'failed', 'Provider preparation failed before any thread was closed. Inspect its current step before retrying.')
            provider_scoped_write_state(entry, state)
            begin
              provider_restore_terminals(entry, snapshot)
            rescue StandardError
              operation['message'] += ' Some terminal clients need dev-session sync.'
            end
          else
            provider_finish(state, 'recovery-required', 'Provider switch paused. Inspect its current step and retry provider recovery; other sessions remain available.')
          end
          provider_scoped_write_state(entry, state)
        end
      end
    end
  end
end
