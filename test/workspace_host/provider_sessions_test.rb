# frozen_string_literal: true

require_relative '../support/workspace_host_test_case'
require 'timeout'

class ScopedProviderTestHost < DevWorkspaceHost::Host
  attr_accessor :scoped_failure, :catalog
  attr_reader :calls, :lock_modes

  def initialize(**arguments)
    super
    @calls, @lock_modes = [], []
  end

  private

  def provider_catalog = @catalog
  def with_current_generation_lock(mode: File::LOCK_EX, **)
    @lock_modes << mode
    yield
  end
  def system!(*arguments) = @calls << arguments
  def provider_worker_pause = throw(:worker_stopped)
  def provider_restore_terminals(*) = nil

  def provider_scoped_helper(entry, action, _snapshot, operation)
    @calls << ['scoped-helper', action, operation.fetch('sessions')]
    raise 'synthetic scoped failure' if @scoped_failure == action
    return {'schema' => 1, 'workspace' => entry.fetch('root'), 'threads' => [], 'loaded' => [], 'blockers' => []} if action == 'scoped-prepare'
    {'verified' => true}
  end

  def provider_helper(entry, action, **options)
    return {'verified' => true} if action == 'preflight'
    raise "unexpected helper #{action}"
  end

  def provider_private_server(_entry, _provider, **) = yield('/synthetic/private-model-socket')

  def quiesce_sessions(_entries, provider_slugs:, **)
    @calls << ['quiesce-scope', provider_slugs]
  end
end

class ForkProviderTestHost < ScopedProviderTestHost
  attr_accessor :after_write
  attr_reader :fork_writes
  def initialize(**arguments)
    super
    @fork_writes = []
  end
  private
  def require_current_package_generation! = nil
  def preselection_session_package = '/nix/store/frozen-package'
  def atomic_private_file(path, data)
    super
    @fork_writes << JSON.parse(data) if path.end_with?('/state.json')
    @after_write&.call(path, data)
  end
end

class WorkspaceHostTest
  def test_provider_transition_recovery_retains_original_maintenance_worker
    with_scoped_provider_host do |host, entry|
      source = host.send(:package_root)
      host.define_singleton_method(:provider_worker_requirement?) { |_| true }
      profile = host.instance_variable_get(:@profile)
      FileUtils.mkdir_p(File.dirname(profile))
      File.symlink(source, profile)
      host.send(:provider_command, ['request', 'example', 'pool', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'])
      state_path = host.send(:provider_state_path, entry)
      original = File.binread(state_path)
      target = make_package(File.dirname(profile), 'forward-target')
      contract = File.join(target, 'share/workspace-portal/runtime-contract.json')
      File.write(contract, JSON.generate(DevWorkspaceHost::RUNTIME_CONTRACT))
      File.unlink(profile)
      File.symlink(target, profile)
      identity = 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb'
      invocation = 'c' * 32
      operation = {'schema' => 2, 'operationId' => identity, 'profile' => profile,
                   'sourcePackage' => source, 'candidatePackage' => target,
                   'cutoverIntent' => true, 'sourcesStopped' => true, 'activationIntent' => true,
                   'activationPackage' => target, 'phase' => 'recovery-required', 'workerInvocation' => invocation,
                   'preparation' => {'switchOperationId' => identity, 'sourcePackage' => source, 'candidatePackage' => target}}
      host.instance_variable_get(:@env)['INVOCATION_ID'] = invocation
      host.define_singleton_method(:maintenance_control) do |request, **|
        raise 'unexpected maintenance effect' unless request == {'action' => 'inspect', 'operationId' => identity}
        {'operation' => operation}
      end
      # The ordinary superseded source cannot use the selected target as authority.
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_provider_package_transition_admission!, entry, target) }
      host.instance_variable_set(:@maintenance_operation, identity)
      host.send(:require_provider_package_transition_admission!, entry, target)
      assert_equal(original, File.binread(state_path))
      {'workerInvocation' => 'd' * 32, 'sourcePackage' => target, 'candidatePackage' => source,
       'sourcesStopped' => false, 'phase' => 'complete'}.each do |field, value|
        saved = operation[field]
        operation[field] = value
        assert_raises(DevWorkspaceHost::Error, field) { host.send(:require_provider_package_transition_admission!, entry, target) }
        operation[field] = saved
      end
      # Owning package recovery never releases an unfinished provider operation.
      state = JSON.parse(original)
      state.fetch('operation')['phase'] = 'applying'
      state.fetch('operation')['stage'] = 'preparing'
      File.write(state_path, JSON.generate(state))
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_provider_package_transition_admission!, entry, target) }
      assert_includes(error.message, 'workspace provider transition is reserved')
    end
  end

  def test_provider_maintenance_fences_all_effect_entries_before_provider_locks
    with_scoped_provider_host do |host, entry|
      profile = host.instance_variable_get(:@profile)
      FileUtils.mkdir_p(File.dirname(profile))
      File.symlink(host.send(:package_root), profile)
      generation = DevWorkspaceHost::Host.instance_method(:with_current_generation_lock)
      host.define_singleton_method(:with_current_generation_lock) do |**options, &block|
        @lock_modes << options.fetch(:mode, File::LOCK_EX)
        generation.bind_call(self, **options, &block)
      end
      id = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
      host.send(:provider_command, ['request', 'example', 'pool', id])
      state_path = host.send(:provider_state_path, entry)
      original = File.binread(state_path)
      area = File.join(host.instance_variable_get(:@state), 'maintenance')
      FileUtils.mkdir_p(area)
      File.write(File.join(area, 'fixture.json'), '{}')
      active = {'phase' => 'pausing', 'operationId' => 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb'}
      checks = 0
      test = self
      host.define_singleton_method(:maintenance_control) do |request, **|
        raise 'unexpected maintenance mutation' unless request == {'action' => 'active'}
        checks += 1
        File.open(transition_lock_file, File::RDWR) { |lock| test.refute(lock.flock(File::LOCK_EX | File::LOCK_NB), 'maintenance check preceded generation ownership') }
        File.open(File.join(provider_directory(entry), 'request.lock'), File::RDWR) { |lock| test.assert(lock.flock(File::LOCK_EX | File::LOCK_NB), 'maintenance check followed provider mutex') }
        {'status' => active.fetch('phase'), 'operation' => active}
      end
      proof = {'schema' => 1, 'kind' => 'member-origin', 'sourcePackage' => host.send(:package_root), 'workspace' => entry.fetch('name'),
        'root' => entry.fetch('root'), 'socket' => host.send(:instance_runtime, entry).fetch(:codex),
        'key' => {'workspace' => entry.fetch('root'), 'slug' => 'one', 'incarnation' => 'c' * 64, 'rootThreadId' => 'root-one', 'member' => 'implementer0', 'originalThreadId' => 'member-one'},
        'expectedRevision' => 1, 'provider' => 'pool', 'rosterRevision' => 1, 'rosterDigest' => 'd' * 64, 'projectId' => id}
      bytes = JSON.generate(proof)
      entries = [
        -> { host.send(:provider_command, ['request', 'example', 'pool', 'eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee']) },
        -> { host.send(:provider_command, ['recover', 'example', id]) },
        -> { host.send(:provider_command, ['cancel', 'example', id]) },
        -> { host.send(:legacy_provider_command, ['request', 'example', 'pool', id]) },
        -> { host.send(:legacy_provider_command, ['recover', 'example']) },
        -> { host.send(:provider_bind_creation, entry, ['one', 'c' * 64, 'pool']) },
        -> { host.send(:provider_bind_root, entry, ['one', 'root-one']) },
        -> { host.instance_variable_set(:@input, StringIO.new(bytes)); host.send(:provider_bind_member, entry, ['one', 'root-one', '--member-registration', Digest::SHA256.hexdigest(bytes)]) },
        -> { host.send(:provider_fork_write_command, entry, 'fork-reserve', [id, '/unused-proof', 'd' * 64, 'reserve']) },
        -> { host.send(:provider_fork_write_command, entry, 'fork-reserve', [id, '/unused-proof', 'd' * 64, 'first-intent']) },
        -> { host.send(:provider_fork_write_command, entry, 'fork-commit', [id, '/unused-proof', 'd' * 64, 'commit']) },
        -> { host.send(:provider_fork_worker_ownership, entry, {}) { flunk 'worker admitted' } },
        -> { host.send(:provider_fork_run_helper, entry, JSON.parse(original).fetch('operation')) },
        -> { host.send(:provider_fork_restore_canceled, entry, {}) }
      ]
      host.calls.clear
      entries.each do |call|
        error = assert_raises(DevWorkspaceHost::Error, &call)
        assert_equal('workspace maintenance must finish or recover before another transition', error.message)
        assert_equal(original, File.binread(state_path))
      end
      %i[provider_fork_reserve provider_fork_first_intent provider_fork_commit provider_fork_selection_only].each do |method|
        host.send(:with_current_generation_lock, mode: File::LOCK_SH) do
          error = assert_raises(DevWorkspaceHost::Error) { host.send(method, entry, id, '/unused-proof', 'd' * 64) }
          assert_equal('workspace maintenance must finish or recover before another transition', error.message)
        end
      end
      assert_operator(checks, :>=, entries.length + 4)
      assert_empty(host.calls)
      refute_path_exists(File.join(host.send(:provider_directory, entry), 'fork-worker.lock'))
      refute_path_exists(File.join(host.send(:provider_directory, entry), 'creation-admission.lock'))
      host.send(:provider_command, ['status', 'example'])
      active['phase'] = 'complete'
      host.send(:provider_command, ['recover', 'example', id])
      assert_equal(original, File.binread(state_path))
      assert_includes(host.calls, ['systemctl', '--user', 'start', host.send(:provider_worker_unit, entry)])
    end
  end

  def test_provider_maintenance_hold_preserves_worker_request_and_recovery
    %w[fork-v1 scoped-v1 legacy].each do |strategy|
      with_scoped_provider_host do |host, entry|
        profile = host.instance_variable_get(:@profile)
        FileUtils.mkdir_p(File.dirname(profile))
        File.symlink(host.send(:package_root), profile)
        id = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
        host.send(:provider_command, ['request', 'example', 'pool', id])
        state = host.send(:provider_state, entry)
        if strategy == 'legacy'
          state['operation'] = state.fetch('operation').slice('id', 'target', 'catalogDigest', 'phase', 'blockers', 'createdAt', 'updatedAt')
        else
          state['operation']['strategy'] = strategy
        end
        host.send(:provider_write_state, entry, state)
        original = File.binread(host.send(:provider_state_path, entry))
        area = File.join(host.instance_variable_get(:@state), 'maintenance')
        FileUtils.mkdir_p(area); File.write(File.join(area, 'fixture.json'), '{}')
        host.define_singleton_method(:maintenance_control) { |*, **| {'status' => 'pausing', 'operation' => {'phase' => 'pausing', 'operationId' => 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb'}} }
        host.calls.clear
        catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
        assert_equal(original, File.binread(host.send(:provider_state_path, entry)), strategy)
        assert_empty(host.calls)
        refute_path_exists(File.join(host.send(:provider_directory, entry), 'fork-worker.lock'))
      end
    end
  end

  def test_provider_maintenance_generation_join_and_old_waiter_refusal
    with_scoped_provider_host do |host, entry|
      profile = host.instance_variable_get(:@profile)
      FileUtils.mkdir_p(File.dirname(profile)); File.symlink(host.send(:package_root), profile)
      generation = DevWorkspaceHost::Host.instance_method(:with_current_generation_lock)
      host.define_singleton_method(:with_current_generation_lock) { |**options, &block| generation.bind_call(self, **options, &block) }
      admitted, release, preparing = Queue.new, Queue.new, Queue.new
      host.define_singleton_method(:provider_request_checkpoint) do |stage|
        if stage == 'service_start_wait'
          admitted << true
          release.pop
        end
      end
      id = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
      request = Thread.new { host.send(:provider_command, ['request', 'example', 'pool', id]) }
      Timeout.timeout(3) { admitted.pop }
      owner_error = nil
      writer = Thread.new do
        preparing << true
        host.send(:with_transition_lock) do
          begin
            host.send(:require_provider_package_transition_admission!, entry, host.send(:package_root))
          rescue DevWorkspaceHost::Error => error
            owner_error = error.message
          end
        end
      end
      Timeout.timeout(3) { preparing.pop }
      refute(writer.join(0.05), 'prepare EX did not join admitted provider SH')
      release << true
      Timeout.timeout(3) { request.value; writer.value }
      assert_nil(owner_error, 'waiting request without native intent must remain eligible to be held')
      assert_equal('waiting', host.send(:provider_state, entry).dig('operation', 'phase'))
      original = File.binread(host.send(:provider_state_path, entry))
      transition = host.method(:with_transition_lock)
      transition.call do
        error = assert_raises(DevWorkspaceHost::Error) { host.send(:provider_command, ['request', 'example', 'pool', id]) }
        assert_equal('workspace package transition is in progress; retry shortly', error.message)
      end
      assert_equal(original, File.binread(host.send(:provider_state_path, entry)))
      waiting = Queue.new
      host.define_singleton_method(:with_transition_lock) do |mode = File::LOCK_EX, &block|
        waiting << true if mode == File::LOCK_SH
        transition.call(mode, &block)
      end
      command = nil
      failure = nil
      transition.call do
        command = Thread.new do
          host.send(:provider_command, ['recover', 'example', id])
        rescue DevWorkspaceHost::Error => error
          failure = error.message
        end
        Timeout.timeout(3) { waiting.pop }
        File.unlink(profile); File.symlink(File.dirname(profile), profile)
      end
      Timeout.timeout(3) { command.value }
      assert_equal('workspace package transition completed while this command waited; rerun it', failure)
      assert_equal(original, File.binread(host.send(:provider_state_path, entry)))
    ensure
      release << true if request&.alive?
      request&.join(3); writer&.join(3); command&.join(3)
    end
  end

  def test_fork_capture_readiness_updates_only_the_exact_unstarted_operation
    [1, 2].each do |version|
      %w[active unproved queued stale-digest changed-operation changed-request canceled advanced snapshot journal verified evidence terminals progress settings].each do |mode|
        with_fork_provider(version:) do |host, entry, operation, path, _digest, source|
          File.unlink(path)
          provider_session_fixture(host, entry, 'one', 'root-one')
          host.define_singleton_method(:provider_thread_environment) { |*| {} }
          expected = nil
          test = self
          host.define_singleton_method(:capture_env!) do |*|
            state = provider_state(entry)
            raw = File.binread(provider_state_path(entry))
            result = {'schema' => 1, 'operationId' => operation, 'verified' => false,
              'previousStateDigest' => Digest::SHA256.hexdigest(raw), 'reason' => {'unproved' => 'source_unproved', 'queued' => 'source_queued'}.fetch(mode, 'source_active')}
            test.assert_equal(File::LOCK_SH, lock_modes.last)
            File.open(File.join(provider_directory(entry), 'fork-worker.lock'), File::RDWR) do |probe|
              test.refute(probe.flock(File::LOCK_EX | File::LOCK_NB), 'capture lost worker ownership')
            end
            case mode
            when 'stale-digest' then result['previousStateDigest'] = 'f' * 64
            when 'changed-operation'
              state['operation']['id'] = 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb'
              provider_write_state(entry, state)
            when 'changed-request'
              state['operation']['target'] = 'openai'
              provider_write_state(entry, state)
            when 'canceled'
              atomic_private_file(File.join(provider_directory(entry), operation + '.control.json'), JSON.generate('operation' => operation, 'cancelRequested' => true))
            when 'advanced'
              state['operation'].merge!('phase' => 'applying', 'stage' => 'preparing')
              state.merge!('schema' => 4, 'workers' => {}, 'bindings' => {}, 'bindingRevision' => 1) if version == 2
              provider_write_state(entry, state)
            when 'snapshot' then atomic_private_file(path, JSON.generate(source))
            when 'journal', 'verified', 'evidence', 'terminals', 'progress', 'settings'
              suffix = mode == 'settings' ? '.settings-mismatch.json' : '.' + mode
              atomic_private_file(path + suffix, '{}')
            end
            expected = File.binread(provider_state_path(entry))
            JSON.generate(result)
          end
          catch(:worker_stopped) { host.send(:run_provider_worker, [entry.fetch('name')]) }
          raw = File.binread(host.send(:provider_state_path, entry))
          if %w[active unproved queued].include?(mode)
            current = host.send(:provider_state, entry).fetch('operation')
            assert_equal([operation, 'waiting', 'draining'], current.values_at('id', 'phase', 'stage'), mode)
            assert_equal(source.fetch('state').fetch('operation')['createdAt'], current['createdAt'])
            assert_equal(source.fetch('state').fetch('operation')['roots'], current['roots'])
            assert_equal(1, current['blockers'].length)
            assert_match({'unproved' => /held/, 'queued' => /queue/}.fetch(mode, /work to finish/), current['blockers'].first)
            refute_equal('2026-11-25T00:00:00Z', current['updatedAt'])
            assert_empty(Dir[path + '*'])
          else
            assert_equal(expected, raw, "stale capture overwrote #{mode} fork-v#{version}")
          end
        end
      end
    end
  end

  def test_stopped_automatic_retry_releases_only_its_unstarted_request
    %w[waiting snapshot stale manual].each do |mode|
      with_fork_provider(version: 2) do |host, entry, operation, path|
        File.unlink(path)
        provider_session_fixture(host, entry, 'one', 'root-one')
        state = host.send(:provider_state, entry)
        unless mode == 'manual'
          state['operation'].merge!('model' => 'fixture-model', 'reasoningEffort' => 'low',
            'automatic' => {'transitionId' => operation, 'failedTurnId' => 'failed', 'retryEpoch' => 1, 'proofDigest' => 'b' * 64})
          host.send(:provider_write_state, entry, state)
        end
        host.define_singleton_method(:provider_thread_environment) { |*| {} }
        host.define_singleton_method(:capture_env!) do |*|
          digest = Digest::SHA256.file(provider_state_path(entry)).hexdigest
          atomic_private_file(path, '{}') if mode == 'snapshot'
          JSON.generate('schema' => 1, 'operationId' => operation, 'verified' => false,
            'previousStateDigest' => mode == 'stale' ? 'f' * 64 : digest, 'reason' => 'retry_stopped')
        end
        run = -> { catch(:worker_stopped) { host.send(:run_provider_worker, [entry.fetch('name')]) } }
        mode == 'manual' ? assert_raises(DevWorkspaceHost::Error, &run) : run.call
        current = host.send(:provider_state, entry).fetch('operation')
        assert_equal(operation, current['id'])
        assert_equal(mode == 'waiting' ? 'canceled' : 'waiting', current['phase'], mode)
        if mode == 'waiting'
          host.define_singleton_method(:capture_env!) { |*| raise 'stale worker invoked helper' }
          host.send(:provider_fork_run_helper, entry, state.fetch('operation'))
          assert_equal(current, host.send(:provider_state, entry).fetch('operation'))
        end
      end
    end
  end

  def test_fork_capture_readiness_does_not_swallow_invalid_results_or_helper_errors
    %w[error invalid-json wrong-operation missing-digest unknown-reason malformed-monitor extra-field success-extra-field oversized].each do |mode|
      with_fork_provider do |host, entry, operation, path|
        File.unlink(path)
        provider_session_fixture(host, entry, 'one', 'root-one')
        host.define_singleton_method(:provider_thread_environment) { |*| {} }
        expected = nil
        host.define_singleton_method(:capture_env!) do |*|
          expected = File.binread(provider_state_path(entry))
          raise DevWorkspaceHost::Error, 'fork source has unproved native execution state' if mode == 'error'
          result = {'schema' => 1, 'operationId' => operation, 'verified' => false,
            'previousStateDigest' => Digest::SHA256.hexdigest(expected), 'reason' => 'source_active'}
          case mode
          when 'invalid-json' then return '{'
          when 'wrong-operation' then result['operationId'] = 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb'
          when 'missing-digest' then result.delete('previousStateDigest')
          when 'unknown-reason' then result['reason'] = 'arbitrary_private_error'
          when 'malformed-monitor'
            result['monitorOperationId'] = 'arbitrary_private_error'
          when 'extra-field' then result['thread'] = 'private-thread'
          when 'success-extra-field' then result['verified'] = true
          when 'oversized' then return ' ' * 4097
          end
          JSON.generate(result)
        end
        assert_raises(StandardError, mode) { host.send(:run_provider_worker, [entry.fetch('name')]) }
        assert_equal(expected, File.binread(host.send(:provider_state_path, entry)), mode)
        assert_empty(Dir[path + '*'])
      end
    end
  end

  def test_applying_fork_view_hides_prior_readiness_blockers_without_changing_evidence
    [1, 2].each do |version|
      with_fork_provider(version:) do |host, entry, operation_id, _path, _digest, source|
        operation = source.fetch('state').fetch('operation')
        operation.merge!('phase' => 'applying', 'blockers' => ['Waiting for source work to finish.'])
        original = Marshal.dump(operation)
        view = host.send(:provider_operation_view, entry, operation)
        assert_equal operation_id, view['id']
        assert_empty view['blockers']
        assert_equal original, Marshal.dump(operation)
        operation['phase'] = 'waiting'
        assert_equal operation['blockers'], host.send(:provider_operation_view, entry, operation)['blockers']
      end
    end
  end

  def test_fork_source_proof_accepts_complete_large_history
    with_fork_provider(version: 2) do |host, entry, operation, path, _, source|
      source['participants'][0]['history'] = {'turns' => [], 'items' => [{'id' => 'large-item', 'text' => 'x' * (17 * 1024 * 1024)}]}
      bytes = JSON.generate(source)
      host.send(:atomic_private_file, path, bytes)
      digest = Digest::SHA256.hexdigest(bytes)
      restored, = host.send(:provider_fork_proof, entry, operation, path, digest)
      assert_equal source, restored
      assert_raises(DevWorkspaceHost::Error) { host.send(:provider_fork_proof, entry, operation, path, '0' * 64) }
      File.chmod(0644, path)
      assert_raises(DevWorkspaceHost::Error) { host.send(:provider_fork_proof, entry, operation, path, digest) }
    end
  end

  def test_fork_writer_decodes_large_source_once_per_callback
    [1024, 4 * 1024 * 1024].each do |size|
      with_fork_provider(version: 2) do |host, entry, operation, path, _, source|
        source['participants'][0]['history'] = {'turns' => [], 'items' => [{'text' => 'x' * size}]}
        bytes = JSON.generate(source)
        host.send(:atomic_private_file, path, bytes)
        digest = Digest::SHA256.hexdigest(bytes)
        runner = Object.new
        runner.define_singleton_method(:project_provider_manifest!) { |*| nil }
        runner.define_singleton_method(:project_provider_authority!) { |*| nil }
        host.define_singleton_method(:provider_fork_session_runner) { |*| runner }
        parses = 0
        counter = TracePoint.new(:call) do |event|
          if event.self.equal?(DevWorkspaceHost::ProviderBindings) && event.method_id == :parse && event.binding.local_variable_get(:data) == bytes
            parses += 1
          end
        end
        counter.enable do
          host.send(:provider_fork_write_command, entry, 'fork-reserve', [operation, path, digest, 'reserve'])
          assert_equal 1, parses, "source bytes=#{size}"
          assert_nil host.instance_variable_get(:@provider_fork_proofs)
          host.send(:provider_fork_write_command, entry, 'fork-reserve', [operation, path, digest, 'first-intent'])
          assert_equal 2, parses, 'a new callback must parse its own source'
        end
      end
    end
  end

  def test_fork_proof_reuse_preserves_fresh_validation_and_immutable_results
    with_fork_provider(version: 2) do |host, entry, operation, path, digest, _|
      bytes = File.binread(path)
      host.send(:with_provider_fork_proofs) do
        read = -> { host.send(:provider_fork_proof, entry, operation, path, digest).first }
        proof = read.call
        assert_same proof, read.call
        assert_raises(FrozenError) { proof['participants'].first['thread'].clear }
        assert_raises(FrozenError) { proof['participants'].clear }
        assert_raises(FrozenError) { proof['workspace'].replace('other') }
        File.chmod(0644, path)
        assert_raises(DevWorkspaceHost::Error, &read)
        File.chmod(0600, path)
        host.send(:atomic_private_file, path, bytes + ' ')
        assert_raises(DevWorkspaceHost::Error, &read)
        host.send(:atomic_private_file, path, bytes)
        original = host.catalog['digest']
        host.catalog['digest'] = 'b' * 64
        assert_raises(DevWorkspaceHost::Error, &read)
        host.catalog['digest'] = original
        assert_same proof, read.call
        host.define_singleton_method(:preselection_session_package) { '/nix/store/changed-package' }
        assert_raises(DevWorkspaceHost::Error, &read)
      end
      assert_nil host.instance_variable_get(:@provider_fork_proofs)
    end
  end

  def test_fork_proof_cache_budget_and_failure_do_not_retain_trees
    with_fork_provider(version: 2) do |host, entry, operation, path, digest, _|
      assert_raises(RuntimeError) do
        host.send(:with_provider_fork_proofs) do
          host.instance_variable_get(:@provider_fork_proofs)[:bytes] = DevWorkspaceHost::CodexProviderHost::PROVIDER_FORK_PROOF_CACHE_BYTES
          first, = host.send(:provider_fork_proof, entry, operation, path, digest)
          second, = host.send(:provider_fork_proof, entry, operation, path, digest)
          assert_equal first, second
          refute_same first, second
          raise 'callback failed'
        end
      end
      assert_nil host.instance_variable_get(:@provider_fork_proofs)
    end
  end

  def with_fork_provider(version: 1, selection_only: false)
    with_scoped_provider_host(host_class: ForkProviderTestHost) do |host, entry|
      operation = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
      socket = host.send(:instance_runtime, entry).fetch(:codex)
      path = File.join(host.send(:provider_directory, entry), "#{operation}.snapshot.json")
      o = {'id' => operation, 'target' => 'pool', 'catalogDigest' => 'a' * 64, 'phase' => 'waiting', 'stage' => 'accepted', 'strategy' => 'fork-v1',
        'session' => 'one', 'sessions' => ['one'], 'roots' => {'one' => 'root-one'}, 'blockers' => [], 'createdAt' => '2026-11-25T00:00:00Z', 'updatedAt' => '2026-11-25T00:00:00Z'}
      if version == 2
        key = {'workspace' => entry['root'], 'slug' => 'one', 'incarnation' => 'c' * 64, 'rootThreadId' => 'root-one', 'member' => 'implementer0', 'originalThreadId' => 'member-one'}
        o.merge!('strategy' => 'fork-v2', 'worker' => key, 'expectedRevision' => 0, 'sourceModel' => 'fixture-model', 'sourceReasoningEffort' => 'low')
        o['target'] = 'openai' if selection_only
      end
      state = {'schema' => 2, 'workspace' => entry['name'], 'root' => entry['root'], 'socket' => socket, 'active' => 'openai', 'sessions' => {}, 'receipts' => {}, 'operation' => o}
      host.send(:provider_locked, entry) { host.send(:provider_write_state, entry, state) }
      raw = File.binread(host.send(:provider_state_path, entry))
      participants = [['lead', 'root-one'], ['implementer0', 'member-one']].map do |member, id|
        key = {'workspace' => entry['root'], 'slug' => 'one', 'incarnation' => 'c' * 64, 'rootThreadId' => 'root-one', 'member' => member, 'originalThreadId' => id}
        {'current' => {'key' => key, 'bindingRequired' => false, 'expectedRevision' => 0, 'provider' => 'openai', 'socket' => socket, 'eligible' => true},
         'thread' => {'id' => id, 'slug' => 'one', 'cwd' => File.join(entry['root'], 'work', 'one')}, 'browserRecords' => {'nextSettings'=>nil, 'activityFinal'=>nil}}
      end
      candidate = host.send(:provider_fork_origin_reservation, state, participants.map { |p| p['current'] })
      candidate['operation'] = o.merge('phase' => 'applying', 'stage' => 'preparing', 'snapshot' => path)
      proof = {'schema' => version, 'strategy' => o.fetch('strategy'), 'operationId' => operation, 'workspace' => entry['name'], 'root' => entry['root'], 'socket' => socket,
        'sourcePackage' => '/nix/store/frozen-package', 'catalogDigest' => 'a' * 64, 'previousStateDigest' => Digest::SHA256.hexdigest(raw),
        'socketIdentity' => 'synthetic-generation', 'rosters' => {'one' => {'rootThreadId' => 'root-one', 'incarnation' => 'c' * 64, 'revision' => 0, 'bindingOriginSchema'=>1}},
        'state' => candidate, 'selection' => {'scope' => 'session', 'session' => 'one', 'provider' => 'pool'}, 'sessions' => ['one'], 'participants' => participants}
      if version == 2
        proof['selection'] = {'scope' => 'worker', 'session' => 'one', 'provider' => o['target'], 'worker' => o['worker']}
        proof['origins'] = participants
        proof['participants'] = selection_only ? [] : [participants[1]]
        proof['unchanged'] = selection_only ? [participants[1]] : []
      end
      bytes = JSON.generate(proof)
      host.send(:atomic_private_file, path, bytes)
      yield host, entry, operation, path, Digest::SHA256.hexdigest(bytes), proof
    end
  end

  def reserve_fork_fixture(host, entry, operation, path, digest)
    host.send(:provider_fork_reserve, entry, operation, path, digest)
    %w[manifest authority].each { |kind| host.send(:provider_fork_project, entry, operation, path, digest, 'one', kind) {} }
  end

  def test_worker_fork_writer_reserves_siblings_and_recovers_exact_seal
    [false, true].each do |selection_only|
      with_fork_provider(version: 2, selection_only:) do |host, entry, operation, path, digest, source|
        verified_digest = verified_fork_fixture(host, entry, operation, path, digest, source)
        original, = host.send(:provider_fork_state, entry)
        assert_equal 4, original['schema']
        assert_equal %w[member-one root-one], original['bindings']['one']['conversations'].keys.sort
        assert_equal({}, original['workers'])
        once = true
        host.after_write = ->(p, _) { if once && p.end_with?('.evidence'); once = false; raise 'seal-before-state'; end }
        assert_raises(RuntimeError) { host.send(:provider_fork_commit, entry, operation, path + '.verified', verified_digest) }
        assert_equal original['bindings'], host.send(:provider_fork_state, entry).first['bindings']
        seal = File.binread(path + '.evidence')
        committed = host.send(:provider_fork_commit, entry, operation, path + '.verified', verified_digest)
        assert_equal seal, File.binread(path + '.evidence')
        assert_equal 2, committed['bindingRevision']
        assert_equal 'openai', committed['active']
        assert_equal({}, committed['sessions'])
        assert_equal original['bindings']['one']['conversations']['root-one'], committed['bindings']['one']['conversations']['root-one']
        key = source['selection']['worker']
        assert_equal selection_only ? 'openai' : 'pool', DevWorkspaceHost::ProviderBindings.worker_override(committed, key)
        assert_equal selection_only ? 'member-one' : 'member-one-child', committed['bindings']['one']['conversations']['member-one']['threadId']
        evidence = JSON.parse(seal)
        assert_equal 2, evidence['schema']
        assert_equal selection_only ? 0 : 1, evidence['participants'].length
        %w[authority recovery terminal].each { |kind| host.send(:provider_fork_project, entry, operation, path, digest, 'one', kind) {} }
        assert_equal 'applied', host.send(:provider_fork_state, entry).first.dig('operation', 'phase')
        if selection_only
          assert_equal original['bindings']['one']['conversations'], committed['bindings']['one']['conversations']
        else
          targets = DevWorkspaceHost::ProviderBindings.receipt_targets(committed, key, true, ->(_) { seal })
          assert_equal %w[member-one-child member-one], targets.map { |r| r['threadId'] }
        end
      end
    end
  end

  def test_unreserved_worker_result_requires_compatible_package_only_while_retained
    with_fork_provider(version: 2) do |host, entry, _, path|
      File.unlink(path)
      host.define_singleton_method(:preselection_session_package) { package_root }
      profile = host.instance_variable_get(:@profile)
      FileUtils.mkdir_p(File.dirname(profile))
      File.symlink(host.send(:package_root), profile)
      target = make_package(File.dirname(profile), 'worker-result-target')
      contract = File.join(target, 'share/workspace-portal/runtime-contract.json')
      current = DevWorkspaceHost::RUNTIME_CONTRACT
      older = current.reject { |key, _| key == 'codexProviderUnreservedTerminal' }
      File.write(contract, JSON.generate(older))
      host.send(:require_provider_package_transition_admission!, entry, target)
      state = host.send(:provider_state, entry)
      %w[canceled failed].each do |phase|
        host.send(:provider_finish, state, phase)
        host.send(:provider_write_state, entry, state)
        [older, current.merge('codexProviderUnreservedTerminal' => 1.0)].each do |invalid|
          File.write(contract, JSON.generate(invalid))
          error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_provider_package_transition_admission!, entry, target) }
          assert_includes(error.message, 'unreserved worker provider result')
        end
        File.write(contract, JSON.generate(current))
        host.send(:require_provider_package_transition_admission!, entry, target)
      end
    end
  end

  def test_worker_state_requires_forward_compatible_package
    with_fork_provider(version: 2) do |host, entry, operation, path, digest, source|
      verified_digest = verified_fork_fixture(host, entry, operation, path, digest, source)
      host.send(:provider_fork_commit, entry, operation, path + '.verified', verified_digest)
      %w[authority recovery terminal].each { |kind| host.send(:provider_fork_project, entry, operation, path, digest, 'one', kind) {} }
      package = make_package(File.dirname(entry['root']), 'worker-binding-target')
      contract_path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      contract = JSON.parse(File.read(contract_path)).merge('codexProviderScopedStateSchema' => 2, 'codexProviderScopedTransitionPolicy' => 1,
        'codexProviderBindingStateSchema' => 3, 'codexProviderForkTransitionPolicy' => 1, 'codexRuntimeAuthoritySchema' => 3)
      File.write(contract_path, JSON.generate(contract))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_provider_state!, package) }
      contract.merge!('codexProviderBindingStateSchema' => 4, 'codexProviderForkTransitionPolicy' => 2, 'codexRuntimeAuthoritySchema' => 4)
      File.write(contract_path, JSON.generate(contract))
      host.send(:require_compatible_provider_state!, package)
    end
  end

  def test_worker_schema_empty_workspace_selection_advances_cas_once
    with_scoped_provider_host(host_class: ForkProviderTestHost) do |host, entry|
      state = {'schema' => 4, 'workspace' => entry['name'], 'root' => entry['root'], 'socket' => host.send(:instance_runtime, entry).fetch(:codex),
        'active' => 'openai', 'bindingRevision' => 1, 'bindings' => {}, 'workers' => {}}
      host.send(:provider_locked, entry) { host.send(:provider_write_state, entry, state) }
      operation = {'id' => 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', 'target' => 'pool', 'catalogDigest' => 'a' * 64,
        'createdAt' => '2026-12-02T00:00:00Z', 'updatedAt' => '2026-12-02T00:00:00Z'}
      selection = {'scope' => 'workspace', 'provider' => 'pool'}
      first = host.send(:provider_fork_selection_only, entry, operation, selection, [])
      assert_equal [4, 2, 'pool'], first.values_at('schema', 'bindingRevision', 'active')
      assert_equal first, host.send(:provider_fork_selection_only, entry, operation, selection, [])
      operation = operation.merge('id' => 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb')
      assert_equal 3, host.send(:provider_fork_selection_only, entry, operation, selection, [])['bindingRevision']
    end
  end

  def verified_fork_fixture(host, entry, operation, path, digest, source)
    reserve_fork_fixture(host, entry, operation, path, digest)
    host.send(:provider_fork_first_intent, entry, operation, path, digest) unless source.fetch('participants').empty?
    journal = JSON.parse(File.binread(path + '.journal'))
    proofs = journal['participants'].map do |p|
      p['state'], p['childThreadId'] = 'verified', p['sourceThreadId'] + '-child'
      bytes = JSON.generate('key' => p['current']['key'], 'sourceThreadId' => p['sourceThreadId'], 'childThreadId' => p['childThreadId'], 'provider' => 'pool',
        'historyDigest' => 'b' * 64, 'settingsDigest' => 'd' * 64, 'titleDigest' => 'e' * 64)
      p['verificationDigest'] = Digest::SHA256.hexdigest(bytes)
      bytes
    end
    journal['stage'] = 'verifying'
    host.send(:atomic_private_file, path + '.journal', JSON.generate(journal))
    verified = source.slice('schema', 'strategy', 'operationId', 'workspace', 'root', 'socket', 'sourcePackage', 'catalogDigest').merge('sourceSnapshotDigest' => digest, 'proofs' => proofs)
    bytes = JSON.generate(verified)
    host.send(:atomic_private_file, path + '.verified', bytes)
    Digest::SHA256.hexdigest(bytes)
  end

  def test_fork_origin_reservation_and_journal_crash_recover_without_selection
    with_fork_provider do |host, entry, operation, path, digest, _source|
      assert_equal(2, host.send(:provider_state, entry).fetch('schema'))
      once = true
      host.after_write = ->(p, _) { if once && p.end_with?('.journal'); once = false; raise 'crash after journal'; end }
      assert_raises(RuntimeError) { host.send(:provider_fork_reserve, entry, operation, path, digest) }
      assert_equal 2, JSON.parse(File.binread(host.send(:provider_state_path, entry)))['schema']
      host.send(:provider_fork_reserve, entry, operation, path, digest)
      state, = host.send(:provider_fork_state, entry)
      assert_equal [3, 1, 'openai'], state.values_at('schema', 'bindingRevision', 'active')
      assert_equal %w[member-one root-one], state['bindings']['one']['conversations'].keys.sort
      assert_equal(3, host.send(:provider_state, entry).fetch('schema'))
      host.send(:provider_fork_reserve, entry, operation, path, digest)
      assert_equal 1, host.send(:provider_fork_state, entry).first['bindingRevision']
    end
  end

  def test_run_codex_admits_only_exact_saved_fork_without_advancing_it
    %w[known-child intent committed source journal missing-journal binding package receipt].each do |fault|
      with_fork_provider do |host, entry, operation, path, digest, source|
        if fault == 'committed'
          verified_digest = verified_fork_fixture(host, entry, operation, path, digest, source)
          host.send(:provider_fork_commit, entry, operation, path + '.verified', verified_digest)
        else
          reserve_fork_fixture(host, entry, operation, path, digest)
          host.send(:provider_fork_first_intent, entry, operation, path, digest)
          unless fault == 'intent'
            journal = JSON.parse(File.binread(path + '.journal'))
            journal['stage'] = 'verifying'
            journal['participants'][0].merge!('state' => 'known-child', 'childThreadId' => 'exact-saved-child')
            host.send(:atomic_private_file, path + '.journal', JSON.generate(journal))
          end
        end
        case fault
        when 'source'
          source['workspace'] = 'foreign'
          host.send(:atomic_private_file, path, JSON.generate(source))
        when 'journal' then host.send(:atomic_private_file, path + '.journal', '{}')
        when 'missing-journal' then File.unlink(path + '.journal')
        when 'binding', 'receipt'
          state = host.send(:provider_state, entry)
          if fault == 'binding'
            state['bindings']['one']['incarnation'] = 'd' * 64
          else
            state['receipts'][operation] = {'target' => 'pool', 'catalogDigest' => 'a' * 64, 'session' => 'one'}
          end
          host.send(:atomic_private_file, host.send(:provider_state_path, entry), JSON.generate(state))
        when 'package'
          host.define_singleton_method(:preselection_session_package) { '/nix/store/other-package' }
        end
        retained = [host.send(:provider_state_path, entry), *Dir[path + '*']].to_h { |p| [p, File.binread(p)] }
        launches = []
        test = self
        host.define_singleton_method(:launch_codex) do |accepted|
          test.assert_equal(entry, accepted)
          test.assert_equal(File::LOCK_SH, lock_modes.last)
          File.open(File.join(provider_directory(entry), 'request.lock'), File::RDWR) do |lock|
            test.refute(lock.flock(File::LOCK_EX | File::LOCK_NB), 'startup lost the saved-operation mutex')
          end
          launches << accepted
        end
        if %w[known-child intent committed].include?(fault)
          host.send(:run_codex, [entry.fetch('name')])
          assert_equal(1, launches.length, fault)
        else
          assert_raises(StandardError, fault) { host.send(:run_codex, [entry.fetch('name')]) }
          assert_empty(launches, fault)
        end
        assert_equal(retained, retained.keys.to_h { |p| [p, File.binread(p)] }, fault)
      end
    end
  end

  def test_saved_fork_reserve_requires_exact_managed_launch_and_inventory
    [true, false].product([false, true]).each do |matches, committed|
      with_fork_provider do |host, entry, operation, path, digest, source|
        if committed
          verified_digest = verified_fork_fixture(host, entry, operation, path, digest, source)
          host.send(:provider_fork_commit, entry, operation, path + '.verified', verified_digest)
          journal = JSON.parse(File.binread(path + '.journal'))
          journal['stage'] = 'committing' # State rename preceded journal acknowledgement.
          host.send(:atomic_private_file, path + '.journal', JSON.generate(journal))
          %i[provider_fork_prepare_origins provider_fork_pause_sources provider_fork_finish_projections].each do |method|
            host.define_singleton_method(method) { |*| raise 'committed admission performed a projection' }
          end
        else
          reserve_fork_fixture(host, entry, operation, path, digest)
          host.send(:provider_fork_first_intent, entry, operation, path, digest)
          journal = JSON.parse(File.binread(path + '.journal'))
          journal['stage'] = 'verifying'
          journal['participants'][0].merge!('state' => 'known-child', 'childThreadId' => 'saved-child')
          host.send(:atomic_private_file, path + '.journal', JSON.generate(journal))
        end
        before = [*Dir[path + '*'], host.send(:provider_state_path, entry)].to_h { |p| [p, File.binread(p)] }
        calls = []
        host.define_singleton_method(:active_codex) { RbConfig.ruby }
        host.define_singleton_method(:registration_plan_for) do |selected, package:|
          calls << [selected, package]
          :exact_plan
        end
        host.define_singleton_method(:load_registration_marker) { |_selected| :strict_marker }
        host.define_singleton_method(:marker_matches_plan?) do |selected, marker, native, plan|
          calls << [selected, marker, native, plan]
          matches
        end
        admission = lambda do
          if committed
            host.send(:provider_fork_write_command, entry, 'fork-reserve', [operation, path, digest, 'reserve'])
          else
            host.send(:provider_fork_reserve, entry, operation, path, digest)
          end
        end
        matches ? admission.call : assert_raises(DevWorkspaceHost::Error, &admission)
        assert_equal([[entry, '/nix/store/frozen-package'], [entry, :strict_marker, File.realpath(RbConfig.ruby), :exact_plan]], calls)
        assert_equal(before, before.keys.to_h { |p| [p, File.binread(p)] })
      end
    end
  end

  def test_fork_cancel_and_first_intent_share_the_request_mutex
    %w[cancel-first intent-first intent-journal-crash].each do |fault|
      with_fork_provider do |host, entry, operation, path, digest, _|
        reserve_fork_fixture(host, entry, operation, path, digest)
        if fault == 'cancel-first'
          host.send(:provider_fork_cancel, entry, operation, path, digest)
          assert_raises(DevWorkspaceHost::CodexProviderHost::ProviderCanceled) { host.send(:provider_fork_first_intent, entry, operation, path, digest) }
          assert_equal 'not-attempted', JSON.parse(File.binread(path + '.journal'))['participants'][0]['state']
        else
          if fault == 'intent-journal-crash'
            once = true
            host.after_write = ->(p, _) { if once && p.end_with?('.journal'); once = false; raise 'lost first-intent write'; end }
            assert_raises(RuntimeError) { host.send(:provider_fork_first_intent, entry, operation, path, digest) }
            assert_equal 'preparing', host.send(:provider_fork_state, entry).first.dig('operation', 'stage')
          else
            host.send(:provider_fork_first_intent, entry, operation, path, digest)
          end
          assert_raises(DevWorkspaceHost::Error) { host.send(:provider_fork_cancel, entry, operation, path, digest) }
          assert_raises(DevWorkspaceHost::Error) { host.send(:provider_fork_first_intent, entry, operation, path, digest) }
          assert_equal 'intent', JSON.parse(File.binread(path + '.journal'))['participants'][0]['state']
        end
      end
    end
  end

  def test_fork_collective_commit_seal_crash_and_forward_terminal_projection
    with_fork_provider do |host, entry, operation, path, digest, source|
      verified_digest = verified_fork_fixture(host, entry, operation, path, digest, source)
      state, = host.send(:provider_fork_state, entry)
      state['bindingRevision'] = 2
      state['bindings']['unrelated'] = {'rootThreadId' => 'other-root', 'incarnation' => 'f' * 64, 'revision' => 2,
        'conversations' => {'other-root' => {'member' => 'lead', 'threadId' => 'other-root', 'provider' => 'openai'}}}
      host.send(:provider_write_state, entry, state)
      once = true
      host.after_write = ->(p, _) { if once && p.end_with?('.evidence'); once = false; raise 'seal before write crash'; end }
      assert_raises(RuntimeError) { host.send(:provider_fork_commit, entry, operation, path + '.verified', verified_digest) }
      old, = host.send(:provider_fork_state, entry)
      assert_equal 'committing', old.dig('operation', 'stage')
      assert_raises(DevWorkspaceHost::Error) { host.send(:provider_fork_binding_write_allowed!, old) }
      seal = File.binread(path + '.evidence')
      committed = host.send(:provider_fork_commit, entry, operation, path + '.verified', verified_digest)
      assert_equal 3, committed['bindingRevision']
      assert_equal old['bindings']['unrelated'], committed['bindings']['unrelated']
      assert_equal seal, File.binread(path + '.evidence')
      assert_equal %w[member-one-child root-one-child], committed['bindings']['one']['conversations'].values.map { |c| c['threadId'] }.sort
      refute JSON.parse(File.binread(path + '.journal')).dig('projections','one','authority')
      host.send(:provider_fork_project, entry, operation, path, digest, 'one', 'authority') {}
      host.send(:provider_fork_project, entry, operation, path, digest, 'one', 'recovery') {}
      assert_raises(RuntimeError) { host.send(:provider_fork_project, entry, operation, path, digest, 'one', 'terminal') { raise 'terminal unavailable' } }
      assert_equal committed['bindings'], host.send(:provider_fork_state, entry).first['bindings']
      host.send(:provider_fork_project, entry, operation, path, digest, 'one', 'terminal') {}
      assert_equal 'applied', host.send(:provider_fork_state, entry).first.dig('operation', 'phase')
      published = host.fork_writes.select { |s| s['schema'] == 3 }.map { |s| s['bindings']['one']['conversations'].values.map { |c| c['threadId'].end_with?('-child') }.uniq }
      assert published.all? { |row| row.length == 1 }, 'partial participants were published'
    end
  end
end

class WorkspaceHostTest
  def test_fork_commit_lost_ack_reuses_exact_seal_and_rejects_changed_evidence
    with_fork_provider do |host, entry, operation, path, digest, source|
      verified_digest = verified_fork_fixture(host, entry, operation, path, digest, source)
      once = true
      host.after_write = lambda do |file, bytes|
        if once && file.end_with?('/state.json') && JSON.parse(bytes).dig('operation', 'stage') == 'restoring-terminals'
          once = false
          raise 'lost collective commit acknowledgement'
        end
      end
      assert_raises(RuntimeError) { host.send(:provider_fork_commit, entry, operation, path + '.verified', verified_digest) }
      seal = File.binread(path + '.evidence')
      committed = host.send(:provider_fork_commit, entry, operation, path + '.verified', verified_digest)
      assert_equal 2, committed['bindingRevision']
      assert_equal seal, File.binread(path + '.evidence')
      bad = JSON.parse(seal)
      bad['participants'][0]['oldProvider'] = 'pool'
      host.send(:atomic_private_file, path + '.evidence', JSON.generate(bad))
      assert_raises(DevWorkspaceHost::Error) { host.send(:provider_fork_commit, entry, operation, path + '.verified', verified_digest) }
      assert_equal committed, host.send(:provider_fork_state, entry).first
    end
  end

  def test_fork_projection_releases_request_mutex_and_preserves_unrelated_writes
    with_fork_provider do |host, entry, operation, path, digest, source|
      verified_digest = verified_fork_fixture(host, entry, operation, path, digest, source)
      host.send(:provider_fork_commit, entry, operation, path + '.verified', verified_digest)
      host.send(:provider_fork_project, entry, operation, path, digest, 'one', 'authority') {}
      host.send(:provider_fork_project, entry, operation, path, digest, 'one', 'recovery') do
        File.open(File.join(host.send(:provider_directory, entry), 'request.lock'), File::RDWR) do |lock|
          assert lock.flock(File::LOCK_EX | File::LOCK_NB), 'projection held request mutex'
          state, = host.send(:provider_fork_state, entry)
          state['bindingRevision'] += 1
          state['bindings']['unrelated'] = {'rootThreadId' => 'other', 'incarnation' => 'e' * 64, 'revision' => state['bindingRevision'],
            'conversations' => {'other' => {'member' => 'lead', 'threadId' => 'other', 'provider' => 'openai'}}}
          host.send(:provider_write_state, entry, state)
        end
      end
      host.send(:provider_fork_project, entry, operation, path, digest, 'one', 'terminal') {}
      final = host.send(:provider_fork_state, entry).first
      assert_equal 3, final['bindingRevision']
      assert_equal 'other', final.dig('bindings', 'unrelated', 'conversations', 'other', 'threadId')
      assert_equal 'applied', final.dig('operation', 'phase')
    end
  end

  def test_fork_selection_only_default_session_inherit_and_noop_stay_legacy
    %w[default session inherit noop].each do |scope|
      with_fork_provider do |host, entry, operation, _path, _digest, source|
        state = source['state']
        state = state.reject { |key, _| %w[bindings bindingRevision operation].include?(key) }.merge('schema' => 2)
        state['sessions']['one'] = {'provider' => 'openai', 'rootThreadId' => 'root-one'} if scope == 'inherit'
        host.send(:provider_write_state, entry, state)
        target = scope == 'default' ? 'pool' : 'openai'
        selection = {'scope' => scope == 'default' ? 'workspace' : 'session', 'provider' => target}
        selection.merge!('session' => 'one') unless scope == 'default'
        selection['inherit'] = true if scope == 'inherit'
        op = source['state']['operation'].merge('target' => target)
        participants = scope == 'default' ? [] : source['participants'].map { |p| p['current'] }
        result = host.send(:provider_fork_selection_only, entry, op, selection, participants)
        assert_equal 2, result['schema']
        refute result.key?('bindings')
        refute result.key?('bindingRevision')
        assert_equal target, result['active'] if scope == 'default'
        refute result['sessions'].key?('one') if scope == 'inherit'
        assert_equal result, host.send(:provider_fork_selection_only, entry, op, selection, participants)
        assert_equal 'applied', result.dig('operation', 'phase')
      end
    end
  end

  def test_fork_corrupt_journal_cannot_admit_cancellation_or_intent
    with_fork_provider do |host, entry, operation, path, digest, _|
      reserve_fork_fixture(host, entry, operation, path, digest)
      host.send(:atomic_private_file, path + '.journal', '{}')
      assert_raises(DevWorkspaceHost::ProviderBindings::Error) { host.send(:provider_fork_cancel, entry, operation, path, digest) }
      assert_raises(DevWorkspaceHost::ProviderBindings::Error) { host.send(:provider_fork_first_intent, entry, operation, path, digest) }
      assert_equal 'applying', host.send(:provider_fork_state, entry).first.dig('operation', 'phase')
    end
  end
end

class WorkspaceHostTest
  def test_scoped_provider_subprocess_uses_registered_workspace_codex_home
    keys = %w[CODEX_HOME CODEX_SQLITE_HOME DEV_WORKSPACE_CODEX_HOME]
    saved = keys.to_h { |key| [key, ENV[key]] }
    Dir.mktmpdir('scoped-provider-environment-test') do |directory|
      root = make_workspace(directory, 'workspace')
      config = File.join(directory, 'registry.json')
      registry = DevWorkspaceHost::Registry.new(config)
      registry.register(name: 'example', root:, hostname: 'workspace.example.test', aliases: [], replace: false)
      package = File.join(directory, 'package')
      executable = File.join(package, 'bin', 'workspace-portal')
      FileUtils.mkdir_p(File.dirname(executable))
      File.write(executable, <<~RUBY)
        #!#{RbConfig.ruby}
        require 'json'
        puts JSON.generate('homes' => ENV.values_at('CODEX_HOME', 'CODEX_SQLITE_HOME', 'DEV_WORKSPACE_CODEX_HOME'), 'arguments' => ARGV)
      RUBY
      File.chmod(0o755, executable)
      entry = registry.find('example')
      operation = {'target' => 'pool', 'id' => 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa',
                   'roots' => {'one' => 'fixture-root'}, 'sessions' => ['one']}
      [nil, File.join(directory, 'incidental-home')].each do |incidental|
        keys.each { |key| incidental ? ENV[key] = incidental : ENV.delete(key) }
        environment = host_environment(directory, config:)
        keys.each { |key| environment[key] = incidental } if incidental
        host = DevWorkspaceHost::Host.new(env: environment, out: StringIO.new, err: StringIO.new)
        host.define_singleton_method(:package_root) { package }
        result = host.send(:provider_scoped_helper, entry, 'scoped-prepare', File.join(directory, 'snapshot.json'), operation)
        expected_home = File.join(environment.fetch('DEV_WORKSPACES_STATE'), 'codex-homes', entry.fetch('name'))
        assert_equal [expected_home] * keys.length, result.fetch('homes')
        arguments = result.fetch('arguments')
        assert_equal ['codex-provider', 'scoped-prepare'], arguments.first(2)
        assert_equal root, arguments[arguments.index('--workspace') + 1]
        assert_equal JSON.generate(operation.fetch('roots')), arguments[arguments.index('--roots') + 1]
        assert_equal 'one', arguments[arguments.index('--sessions') + 1]
      end
    end
  ensure
    saved&.each { |key, value| value ? ENV[key] = value : ENV.delete(key) }
  end

  def test_archived_bound_manifest_requires_all_three_exact_package_capabilities
    with_scoped_provider_host do |host, entry|
      package = make_package(File.dirname(entry.fetch('root')), 'binding-package')
      directory = File.join(entry.fetch('root'), 'archive', 'bound')
      FileUtils.mkdir_p(directory)
      manifest = {'schema' => 6, 'slug' => 'bound', 'repositories' => [],
        'archive_operation_id' => 'd' * 64, 'finalized_at' => '2026-11-25T12:00:00Z',
        'codex' => {'thread_id' => 'origin', 'socket_path' => host.send(:instance_runtime, entry).fetch(:codex),
          'client_version' => '0.172.0', 'binding_schema' => 3, 'binding_origin_schema' => 3}}
      path = File.join(directory, 'portal.yml')
      File.write(path, YAML.dump(manifest))
      contract_path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      base = JSON.parse(File.read(contract_path)).merge('codexProviderScopedStateSchema' => 2, 'codexProviderScopedTransitionPolicy' => 1)
      required = {'codexProviderBindingStateSchema' => 3, 'codexProviderForkTransitionPolicy' => 1, 'codexRuntimeAuthoritySchema' => 3}
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_provider_state!, package) }
      complete = base.merge(required)
      required.each do |key, value|
        [nil, value.to_s, value.to_f, value + 1].each do |wrong|
          File.write(contract_path, JSON.generate(complete.merge(key => wrong)))
          assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_provider_state!, package) }
        end
        File.write(contract_path, JSON.generate(complete.reject { |k, _| k == key }))
        assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_provider_state!, package) }
      end
      File.write(contract_path, JSON.generate(complete))
      host.send(:require_compatible_provider_state!, package)
      File.write(path, YAML.dump(manifest.merge('archive_operation_id' => '')))
      assert_raises(DevSession::Error) { host.send(:require_compatible_provider_state!, package) }
    end
  end

  def test_bound_monitor_saved_target_requires_same_three_package_capabilities
    with_scoped_provider_host do |host, entry|
      package = make_package(File.dirname(entry.fetch('root')), 'monitor-package')
      directory = File.join(host.instance_variable_get(:@state), 'monitor-operations', 'workspace')
      FileUtils.mkdir_p(directory, mode: 0700)
      path = File.join(directory, 'operation.json')
      File.write(path, JSON.generate('owner' => {'runtimeSchema' => 3, 'rootThreadId' => 'origin', 'leadThreadId' => 'child'}), mode: 'w', perm: 0600)
      contract_path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      base = JSON.parse(File.read(contract_path)).merge('workspaceReportingPolicy' => 4,
        'monitorOperationStateSchema' => 1, 'monitorOperationPolicy' => 1)
      File.write(contract_path, JSON.generate(base))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_monitor_operations!, package) }
      File.write(contract_path, JSON.generate(base.merge('codexProviderBindingStateSchema' => 3,
        'codexProviderForkTransitionPolicy' => 1, 'codexRuntimeAuthoritySchema' => 3)))
      host.send(:require_compatible_monitor_operations!, package)
      observer = File.join(directory, 'observers', 'observer.json')
      FileUtils.mkdir_p(File.dirname(observer), mode: 0700)
      File.rename(path, observer)
      File.write(contract_path, JSON.generate(base))
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_monitor_operations!, package) }
      File.write(contract_path, JSON.generate(base.merge('codexProviderBindingStateSchema' => 3,
        'codexProviderForkTransitionPolicy' => 1, 'codexRuntimeAuthoritySchema' => 3,
        'monitorObserverStateSchema' => 1, 'monitorObserverLifecyclePolicy' => 1)))
      host.send(:require_compatible_monitor_operations!, package)
      File.write(observer, '{')
      assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_monitor_operations!, package) }
    end
  end

  def test_retained_workflow_sources_require_complete_target_support
    require_relative '../support/pi_creation_fixture'
    extend PiCreationFixture
    %w[questions plans tool_policy role_instructions].each do |kind|
      with_transition_host do |host, paths|
        workspace = host.send(:registry).entries.first.fetch('root')
        state = host.instance_variable_get(:@state)
        saved = write_pi_creation_records(state, workspace, pi_creation_records(workspace), receipt: false)
        File.unlink(saved.fetch(:binding))
        member = {'address' => 'lead', 'incarnation' => 'b' * 64, 'nativeId' => 'native-lead', 'creationId' => 'd' * 64}
        claim = {'source' => {'kind' => kind, 'id' => 'f' * 64},
          'session' => {'workspace' => workspace, 'slug' => 'example', 'incarnation' => 'a' * 64}, 'members' => [member]}
        host.team_preflight_output = JSON.generate('schema' => 1, 'required' => true, 'sessions' => [claim])
        path = File.join(host.candidate, 'share/workspace-portal/runtime-contract.json')
        complete = JSON.parse(File.read(path)).merge(WorkspaceSessionBackends::FIELDS).merge('piTeamRecords' => WorkspaceSessionBackends::TEAM_FIELDS).merge(WorkspaceSessionBackends::WORKFLOW_FIELDS)
        complete['piRoleInstructions'] = 1 if kind == 'role_instructions'
        File.write(path, JSON.generate(complete))
        host.send(:require_compatible_session_backends!, host.candidate)
        if kind == 'role_instructions'
          [nil, false, '1', 1.0, 0, 2].each do |version|
            File.write(path, JSON.generate(complete.merge('piRoleInstructions' => version)))
            error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate) }
            assert_match(/role instructions/, error.message)
          end
          File.write(path, JSON.generate(complete.reject { |key, _| key == 'piRoleInstructions' }))
          assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate) }
        end
        WorkspaceSessionBackends::WORKFLOW_FIELDS.each_key do |field|
          File.write(path, JSON.generate(complete.reject { |key, _| key == field }))
          error = assert_raises(DevWorkspaceHost::Error) { host.send(:require_compatible_session_backends!, host.candidate) }
          assert_match(/workflow/, error.message)
        end
        refute(File.exist?(host.instance_variable_get(:@profile)))
        refute_includes(host.events, [:sessions_quiesced])
        refute_includes(host.events, [:configured])
      end
    end
  end

  def with_scoped_provider_host(host_class: ScopedProviderTestHost)
    Dir.mktmpdir('scoped-provider-host-test') do |directory|
      root = make_workspace(directory, 'workspace')
      config = File.join(directory, 'config', 'registry.json')
      registry = DevWorkspaceHost::Registry.new(config)
      registry.register(name: 'example', root:, hostname: 'workspace.example.test', aliases: [], replace: false)
      host = host_class.new(env: host_environment(directory, config:), out: StringIO.new, err: StringIO.new)
      host.catalog = {'digest' => 'a' * 64, 'catalog' => {'schema' => 1, 'initialProvider' => 'openai', 'providers' => [
        {'id' => 'openai', 'label' => 'Subscription', 'kind' => 'subscription'},
        {'id' => 'pool', 'label' => 'Pool', 'kind' => 'codex-lb', 'baseURL' => 'http://127.0.0.1:2455/v1', 'tokenFile' => '/private/token'}
      ]}}
      yield host, registry.find('example')
    end
  end
  def provider_session_fixture(host, entry, slug, root)
    directory = File.join(entry.fetch('root'), 'work', slug)
    FileUtils.mkdir_p(directory)
    File.write(File.join(directory, 'portal.yml'), YAML.dump({
      'schema' => 1, 'slug' => slug, 'repositories' => [], 'artifacts' => [],
      'codex' => {'thread_id' => root, 'socket_path' => host.send(:instance_runtime, entry).fetch(:codex), 'client_version' => '0.163.0'},
      'creation' => {'state' => 'ready'}
    }))
  end

  # These controls retain pre-upgrade scoped-v1 recovery. New public requests
  # use fork-v1; only the fixture's accepted strategy is restored here.
  def accept_retained_scoped_request(host, entry, arguments)
    host.send(:provider_command, arguments)
    host.send(:provider_locked, entry) do
      state = host.send(:provider_state, entry)
      if state.dig('operation', 'strategy') == 'fork-v1'
        state.fetch('operation')['strategy'] = 'scoped-v1'
        host.send(:provider_write_state, entry, state)
      end
    end
  end

  def test_public_provider_request_uses_fork_and_keeps_pending_replay_and_empty_scope
    with_scoped_provider_host do |host, entry|
      provider_session_fixture(host, entry, 'one', 'root-one')
      id = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
      arguments = ['request', 'example', 'pool', id, '--session', 'one']
      command = ['systemctl', '--user', 'enable', '--no-reload', '--now', host.send(:provider_worker_unit, entry)]
      host.define_singleton_method(:system!) do |*call|
        super(*call)
        raise DevWorkspaceHost::Error, 'synthetic service failure'
      end
      error = assert_raises(DevWorkspaceHost::Error) { host.send(:provider_command, arguments) }
      assert_equal('synthetic service failure', error.message)
      assert_equal([command], host.calls)
      failed = File.binread(host.send(:provider_state_path, entry))
      assert_equal({'target' => 'pool', 'catalogDigest' => 'a' * 64, 'session' => 'one'}, JSON.parse(failed).dig('receipts', id))
      assert_equal('waiting', JSON.parse(failed).dig('operation', 'phase'))
      assert_equal('', host.instance_variable_get(:@out).string)
      host.singleton_class.remove_method(:system!)
      host.calls.clear
      diagnostics = host.instance_variable_get(:@err)
      diagnostics.truncate(0)
      diagnostics.rewind
      host.send(:provider_command, arguments)
      assert_equal(failed, File.binread(host.send(:provider_state_path, entry)))
      checkpoints = %w[begin request_lock_wait request_lock_acquired service_start_wait service_start_complete status_output complete].map do |stage|
        "workspace-host: provider_request stage=#{stage}\n"
      end.join
      assert_equal(checkpoints, host.instance_variable_get(:@err).string)
      assert_operator(checkpoints.bytesize, :<, 512)
      assert_equal([command], host.calls)
      assert_equal(host.send(:provider_public_status, entry), JSON.parse(host.instance_variable_get(:@out).string))
      before = File.binread(host.send(:provider_state_path, entry))
      state = host.send(:provider_state, entry)
      assert_equal('fork-v1', state.dig('operation', 'strategy'))
      assert_equal('waiting', state.dig('operation', 'phase'))
      host.send(:provider_command, arguments)
      assert_equal(before, File.binread(host.send(:provider_state_path, entry)))
      assert_equal([command, command], host.calls)
      other = arguments.dup
      other[3] = 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb'
      assert_raises(DevWorkspaceHost::Error) { host.send(:provider_command, other) }
      assert_includes(diagnostics.string, "workspace-host: provider_request stage=rejected_busy\n")
      assert_equal(before, File.binread(host.send(:provider_state_path, entry)))
      host.send(:provider_command, ['cancel', 'example', id])
      assert_equal('canceled', host.send(:provider_state, entry).dig('operation', 'phase'))
    end
    with_scoped_provider_host do |host, entry|
      profile = host.instance_variable_get(:@profile)
      FileUtils.mkdir_p(File.dirname(profile))
      File.symlink(host.send(:package_root), profile)
      host.send(:provider_command, ['request', 'example', 'pool', 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb'])
      catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
      state = host.send(:provider_state, entry)
      assert_equal('pool', state.fetch('active'))
      assert_equal('applied', state.dig('operation', 'phase'))
      refute(state.key?('bindings'))
      refute(host.calls.any? { |call| call.first == 'scoped-helper' })
    end
  end

  def test_provider_request_flushes_boundaries_before_interrupted_service_start
    with_scoped_provider_host do |host, entry|
      provider_session_fixture(host, entry, 'one', 'root-one')
      id = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
      reader, diagnostics = IO.pipe
      gate, release = IO.pipe
      command, invocation = IO.pipe
      diagnostics.sync = false
      child = fork do
        [reader, release, command].each(&:close)
        host.instance_variable_set(:@err, diagnostics)
        host.define_singleton_method(:system!) do |*arguments|
          invocation.puts(JSON.generate(arguments))
          invocation.flush
          gate.read(1)
        end
        host.send(:provider_command, ['request', 'example', 'pool', id, '--session', 'one'])
        exit!(0)
      rescue StandardError => error
        warn(error.full_message)
        exit!(1)
      end
      [diagnostics, gate, invocation].each(&:close)
      prefix = %w[begin request_lock_wait request_lock_acquired service_start_wait].map do |stage|
        "workspace-host: provider_request stage=#{stage}\n"
      end
      prefix.each { |line| assert_equal(line, Timeout.timeout(5) { reader.gets }) }
      assert_equal(['systemctl', '--user', 'enable', '--no-reload', '--now', host.send(:provider_worker_unit, entry)],
                   JSON.parse(Timeout.timeout(5) { command.gets }))
      state = JSON.parse(File.binread(host.send(:provider_state_path, entry)))
      assert_equal(id, state.dig('operation', 'id'))
      assert_equal('waiting', state.dig('operation', 'phase'))
      assert_equal('accepted', state.dig('operation', 'stage'))
      assert_equal({'one' => 'root-one'}, state.dig('operation', 'roots'))
      assert_equal({'target' => 'pool', 'catalogDigest' => 'a' * 64, 'session' => 'one'}, state.dig('receipts', id))
      Process.kill('TERM', child)
      _, status = Timeout.timeout(5) { Process.waitpid2(child) }
      child = nil
      assert_equal(Signal.list.fetch('TERM'), status.termsig)
      assert_equal('', Timeout.timeout(5) { reader.read }, 'no completion or status marker follows interruption')
      assert_equal('', Timeout.timeout(5) { command.read }, 'the service command is invoked once')
    ensure
      if child
        Process.kill('KILL', child) rescue Errno::ESRCH
        Timeout.timeout(5) { Process.waitpid(child) }
      end
      [reader, diagnostics, gate, release, command, invocation].compact.each { |io| io.close unless io.closed? }
    end
  end

  def test_scoped_provider_switch_never_stops_the_shared_daemon_or_other_sessions
    with_scoped_provider_host do |host, entry|
      provider_session_fixture(host, entry, 'one', 'root-one')
      provider_session_fixture(host, entry, 'two', 'root-two')
      accept_retained_scoped_request(host, entry, ['request', 'example', 'pool', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', '--session', 'one'])
      catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
      state = host.send(:provider_state, entry)
      assert_equal 2, state['schema']
      assert_equal 'applied', state.dig('operation', 'phase')
      assert_equal 'openai', state['active']
      assert_equal({'provider' => 'pool', 'rootThreadId' => 'root-one'}, state.dig('sessions', 'one'))
      refute state.fetch('sessions').key?('two')
      assert_includes host.calls, ['quiesce-scope', ['one']]
      refute host.calls.any? { |call| call.include?('stop') || call.include?('restart') }
      assert host.lock_modes.all? { |mode| (mode & File::LOCK_EX).zero? }
    end
  end

  def test_workspace_default_preserves_explicit_selection_and_inherit_clears_it
    with_scoped_provider_host do |host, entry|
      provider_session_fixture(host, entry, 'one', 'root-one')
      provider_session_fixture(host, entry, 'two', 'root-two')
      accept_retained_scoped_request(host, entry, ['request', 'example', 'openai', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', '--session', 'one'])
      assert_equal 'applied', host.send(:provider_state, entry).dig('operation', 'phase')
      accept_retained_scoped_request(host, entry, ['request', 'example', 'pool', 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb'])
      catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
      state = host.send(:provider_state, entry)
      assert_equal ['two'], state.dig('operation', 'sessions')
      assert_equal 'pool', state['active']
      assert_equal 'openai', host.send(:provider_session_selection, entry, state, 'one')
      accept_retained_scoped_request(host, entry, ['request', 'example', 'pool', 'cccccccc-cccc-4ccc-8ccc-cccccccccccc', '--session', 'one', '--inherit'])
      catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
      state = host.send(:provider_state, entry)
      refute state.fetch('sessions').key?('one')
      assert_equal 'pool', host.send(:provider_session_selection, entry, state, 'one')
    end
  end

  def test_scoped_failure_stays_visible_until_recovery_and_never_compensates_other_threads
    with_scoped_provider_host do |host, entry|
      provider_session_fixture(host, entry, 'one', 'root-one')
      id = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
      accept_retained_scoped_request(host, entry, ['request', 'example', 'pool', id, '--session', 'one'])
      host.scoped_failure = 'scoped-switch'
      catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
      assert_equal 'recovery-required', host.send(:provider_state, entry).dig('operation', 'phase')
      calls = host.calls.count { |call| call[0] == 'scoped-helper' }
      catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
      assert_equal calls, host.calls.count { |call| call[0] == 'scoped-helper' }
      host.scoped_failure = nil
      host.send(:provider_command, ['recover', 'example', id])
      catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
      assert_equal 'applied', host.send(:provider_state, entry).dig('operation', 'phase')
      refute host.calls.any? { |call| call[0] == 'private' || call.include?('stop') }
    end
  end

  def test_waiting_request_refuses_a_replacement_root
    with_scoped_provider_host do |host, entry|
      provider_session_fixture(host, entry, 'one', 'original-root')
      accept_retained_scoped_request(host, entry, ['request', 'example', 'pool', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', '--session', 'one'])
      provider_session_fixture(host, entry, 'one', 'replacement-root')
      catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
      assert_equal 'failed', host.send(:provider_state, entry).dig('operation', 'phase')
      refute host.calls.any? { |call| %w[scoped-helper quiesce-scope].include?(call.first) }
    end
  end

  def test_creation_provider_is_bound_to_incarnation_and_then_exact_root
    %w[creation fork].each do |kind|
    with_scoped_provider_host do |host, entry|
      provider_session_fixture(host, entry, 'one', 'original-root')
      locks = File.join(entry.fetch('root'), 'worktrees', '.locks')
      FileUtils.mkdir_p(locks)
      journal = File.join(locks, "one.#{kind}.json")
      File.write(journal, JSON.generate('schema' => kind == 'fork' ? 2 : 1, 'slug' => 'one', 'state' => 'creating', 'tmux_identity' => 'b' * 64, 'provider' => 'pool'))
      File.chmod(0o600, journal)
      host.send(:provider_bind_creation, entry, ['one', 'b' * 64, 'pool'])
      host.send(:provider_bind_creation, entry, ['one', 'b' * 64])
      assert_raises(DevWorkspaceHost::Error) { host.send(:provider_bind_creation, entry, ['one', 'b' * 64, 'openai']) }
      host.send(:provider_bind_root, entry, ['one', 'original-root'])
      assert_equal 'pool', host.send(:provider_session_selection, entry, host.send(:provider_state, entry), 'one')
      provider_session_fixture(host, entry, 'one', 'replacement-root')
      File.write(journal, JSON.generate('schema' => 1, 'slug' => 'one', 'state' => 'creating', 'tmux_identity' => 'c' * 64))
      host.send(:provider_bind_creation, entry, ['one', 'c' * 64])
      refute host.send(:provider_state, entry).fetch('sessions').key?('one')
      assert_equal 'openai', host.send(:provider_session_selection, entry, host.send(:provider_state, entry), 'one')
    end
  end
    end

  def test_invalid_scoped_stage_or_root_set_never_reaches_the_worker
    with_scoped_provider_host do |host, entry|
      provider_session_fixture(host, entry, 'one', 'original-root')
      accept_retained_scoped_request(host, entry, ['request', 'example', 'pool', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', '--session', 'one'])
      original = host.send(:provider_state, entry)
      [ ['stage', 'unknown'], ['roots', {}], ['sessions', ['one', 'one']] ].each do |key, value|
        state = Marshal.load(Marshal.dump(original))
        state.fetch('operation')[key] = value
        host.send(:provider_write_state, entry, state)
        assert_raises(DevWorkspaceHost::Error) { host.send(:provider_state, entry) }
      end
    end
  end

  def test_default_scope_waits_for_admitted_creation_before_freezing_roots
    with_scoped_provider_host do |host, entry|
      provider_session_fixture(host, entry, 'one', 'root-one')
      accept_retained_scoped_request(host, entry, ['request', 'example', 'pool', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'])
      path = File.join(host.send(:provider_directory, entry), 'creation-admission.lock')
      File.open(path, File::RDWR | File::CREAT, 0o600) do |creator|
        creator.flock(File::LOCK_SH)
        catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
        assert_equal 'waiting', host.send(:provider_state, entry).dig('operation', 'phase')
        assert_equal 'waiting-creation', host.send(:provider_state, entry).dig('operation', 'stage')
        provider_session_fixture(host, entry, 'new', 'new-root')
      end
      catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
      state = host.send(:provider_state, entry)
      assert_equal 'applied', state.dig('operation', 'phase')
      assert_equal %w[new one], state.dig('operation', 'sessions').sort
      assert_equal 'new-root', state.dig('operation', 'roots', 'new')
    end
  end
end

class CancelPreparationProviderHost < ScopedProviderTestHost
  attr_accessor :cancel_at, :restore_failure
  attr_reader :restoration_state, :late_cancel_error

  private

  def provider_scoped_helper(entry, action, snapshot, operation)
    provider_control(entry, 'cancel', [operation.fetch('id')]) if @cancel_at == action
    super
  end

  def provider_helper(entry, action, **options)
    provider_control(entry, 'cancel', [provider_state(entry).dig('operation', 'id')]) if @cancel_at == 'preflight' && action == 'preflight'
    super
  end

  def provider_scoped_begin_switch!(entry, state)
    provider_control(entry, 'cancel', [state.dig('operation', 'id')]) if @cancel_at == 'before-fence'
    super
    if @cancel_at == 'after-fence'
      begin
        provider_control(entry, 'cancel', [state.dig('operation', 'id')])
      rescue DevWorkspaceHost::Error => error
        @late_cancel_error = error.message
      end
    end
  end

  def provider_restore_terminals(entry, *)
    @restoration_state = provider_state(entry).fetch('operation').dup
    raise 'synthetic terminal failure' if @restore_failure
  end
end

class WorkspaceHostTest
  def test_cancel_preparation_preserves_reservation_until_terminals_are_restored
    %w[scoped-prepare preflight before-fence].each do |stage|
      with_scoped_provider_host(host_class: CancelPreparationProviderHost) do |host, entry|
        provider_session_fixture(host, entry, 'one', 'root-one')
        id = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
        host.cancel_at = stage
        accept_retained_scoped_request(host, entry, ['request', 'example', 'pool', id, '--session', 'one'])
        catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
        state = host.send(:provider_state, entry)
        assert_equal 'canceled', state.dig('operation', 'phase'), stage
        assert_equal 'openai', state['active']
        assert_nil state.dig('sessions', 'one')
        assert_equal 'applying', host.restoration_state['phase']
        assert host.restoration_state['cancelRequested']
        refute host.calls.any? { |call| call[0] == 'scoped-helper' && call[1] == 'scoped-switch' }
      end
    end
  end

  def test_late_cancel_cannot_race_past_the_switching_fence
    with_scoped_provider_host(host_class: CancelPreparationProviderHost) do |host, entry|
      provider_session_fixture(host, entry, 'one', 'root-one')
      host.cancel_at = 'after-fence'
      accept_retained_scoped_request(host, entry, ['request', 'example', 'pool', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', '--session', 'one'])
      catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
      assert_match(/preparation has ended/, host.late_cancel_error)
      assert_equal 'applied', host.send(:provider_state, entry).dig('operation', 'phase')
    end
  end

  def test_cancel_intent_survives_stale_writes_and_worker_restart
    with_scoped_provider_host(host_class: CancelPreparationProviderHost) do |host, entry|
      provider_session_fixture(host, entry, 'one', 'root-one')
      id = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
      accept_retained_scoped_request(host, entry, ['request', 'example', 'pool', id, '--session', 'one'])
      stale = host.send(:provider_state, entry)
      stale['operation']['phase'], stale['operation']['stage'] = 'applying', 'preparing'
      host.send(:provider_write_state, entry, stale)
      host.send(:provider_command, ['cancel', 'example', id])
      host.send(:provider_scoped_write_state, entry, stale)
      assert host.send(:provider_state, entry).dig('operation', 'cancelRequested')
      host.restore_failure = true
      catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
      result = host.send(:provider_state, entry)
      assert_equal 'canceled', result.dig('operation', 'phase')
      assert_match(/terminal clients need dev-session sync/, result.dig('operation', 'message'))
      refute host.calls.any? { |call| call[0] == 'scoped-helper' }
    end
  end

  def test_dismiss_preserves_failure_identity_timestamp_and_routing
    with_scoped_provider_host do |host, entry|
      provider_session_fixture(host, entry, 'one', 'root-one')
      id = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
      accept_retained_scoped_request(host, entry, ['request', 'example', 'pool', id, '--session', 'one'])
      host.scoped_failure = 'scoped-prepare'
      catch(:worker_stopped) { host.send(:run_provider_worker, ['example']) }
      before = host.send(:provider_state, entry)
      host.send(:provider_command, ['dismiss', 'example', id])
      after = host.send(:provider_state, entry)
      assert after.dig('operation', 'dismissed')
      persisted = JSON.parse(File.read(host.send(:provider_state_path, entry)))
      refute persisted.fetch('operation').key?('dismissed')
      refute persisted.fetch('operation').key?('cancelRequested')
      assert_equal before['operation'], after['operation'].reject { |key, _| key == 'dismissed' }
      assert_equal 'openai', after['active']
      assert_equal before.dig('operation', 'updatedAt'), host.send(:provider_operation_view, entry, after['operation'])['finishedAt']
      assert_raises(DevWorkspaceHost::Error) { host.send(:provider_command, ['dismiss', 'example', 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb']) }
    end
  end
end

class WorkspaceHostTest
  def test_creation_writers_preserve_sealed_state_and_refuse_changed_package_or_owner
    original_contract = DevWorkspaceHost::RUNTIME_CONTRACT
    required = {'codexProviderBindingStateSchema' => 4, 'codexProviderForkTransitionPolicy' => 2, 'codexRuntimeAuthoritySchema' => 4}
    faults = %w[explicit inherited generation committing scope selection-incarnation binding-incarnation selection-root selection-provider]
    required.each { |key, expected| [nil, 'wrong', expected.to_f].each { |value| faults << [key, value] } }
    faults.each do |fault|
      with_fork_provider do |host, entry, operation, path, digest, source|
        verified_digest = verified_fork_fixture(host, entry, operation, path, digest, source)
        host.send(:provider_fork_commit, entry, operation, path + '.verified', verified_digest)
        %w[authority recovery terminal].each { |kind| host.send(:provider_fork_project, entry, operation, path, digest, 'one', kind) {} }
        state, = host.send(:provider_fork_state, entry)
        slug, incarnation, root = 'destination', 'b' * 64, 'destination-root'
        slug = 'one' if fault == 'binding-incarnation'
        provider_session_fixture(host, entry, slug, root)
        journal = File.join(entry.fetch('root'), 'worktrees', '.locks', "#{slug}.fork.json")
        FileUtils.mkdir_p(File.dirname(journal))
        intent = {'schema' => 1, 'slug' => slug, 'state' => 'creating', 'tmux_identity' => incarnation}
        intent.merge!('schema' => 2, 'provider' => 'pool') unless fault == 'inherited'
        File.write(journal, JSON.generate(intent), mode: 'w', perm: 0600)
        state['sessions'][slug] = {'provider' => 'pool', 'creationId' => 'f' * 64} if fault == 'selection-incarnation'
        state['sessions'][slug] = {'provider' => 'pool', 'creationId' => incarnation, 'rootThreadId' => 'saved-root'} if fault == 'selection-root'
        state['sessions'][slug] = {'provider' => 'openai', 'creationId' => incarnation} if fault == 'selection-provider'
        if %w[committing scope].include?(fault)
          state['operation'].merge!('phase' => 'applying', 'stage' => fault == 'committing' ? 'committing' : 'preparing')
        end
        host.send(:provider_write_state, entry, state)
        state_path = host.send(:provider_state_path, entry)
        before = File.binread(state_path)
        seal = File.binread(path + '.evidence')
        contract = original_contract.merge(required)
        contract[fault[0]] = fault[1] if fault.is_a?(Array)
        DevWorkspaceHost.send(:remove_const, :RUNTIME_CONTRACT)
        DevWorkspaceHost.const_set(:RUNTIME_CONTRACT, contract.freeze)
        # Exercise the real selected-generation validator; transition locking is
        # doubled by ScopedProviderTestHost, unlike the command composition.
        profile = host.instance_variable_get(:@profile)
        FileUtils.mkdir_p(File.dirname(profile))
        File.symlink(fault == 'generation' ? entry.fetch('root') : host.send(:package_root), profile)
        validator = DevWorkspaceHost::Host.instance_method(:require_current_package_generation!)
        host.define_singleton_method(:require_current_package_generation!) { validator.bind_call(self) }
        host.after_write = lambda do |file, _|
          next unless file == state_path
          File.open(File.join(File.dirname(file), 'request.lock'), File::RDWR) do |contender|
            refute(contender.flock(File::LOCK_EX | File::LOCK_NB), 'writer lost the request mutex')
          end
        end
        if %w[explicit inherited].include?(fault)
          arguments = [slug, incarnation]
          arguments << 'pool' if fault == 'explicit'
          host.send(:provider_bind_creation, entry, arguments)
          host.send(:provider_bind_creation, entry, [slug, incarnation])
          host.send(:provider_bind_root, entry, [slug, root])
          after, = host.send(:provider_fork_state, entry)
          if fault == 'inherited'
            assert_equal(before, File.binread(state_path), 'inherited selection must remain an exact no-op')
          else
            assert_equal({'provider' => 'pool', 'creationId' => incarnation, 'rootThreadId' => root}, after.fetch('sessions').fetch(slug))
            after.fetch('sessions').delete(slug)
            assert_equal(state, after, 'creation writer changed sealed or unrelated state')
          end
        elsif %w[selection-root selection-provider].include?(fault)
          error = assert_raises(DevWorkspaceHost::Error) { host.send(:provider_bind_root, entry, [slug, root]) }
          assert_includes(error.message, 'accepted creation selection')
          assert_equal(before, File.binread(state_path), fault)
        else
          error = assert_raises(DevWorkspaceHost::Error, fault.inspect) { host.send(:provider_bind_creation, entry, [slug, incarnation, 'pool']) }
          expected = fault.is_a?(Array) ? 'consumers are unavailable' : {
            'generation' => 'superseded package generation', 'committing' => 'sealed provider commit', 'scope' => 'scope is fenced',
            'selection-incarnation' => 'another selection incarnation', 'binding-incarnation' => 'existing binding'
          }.fetch(fault)
          assert_includes(error.message, expected, fault.inspect)
          assert_raises(DevWorkspaceHost::Error, fault.inspect) { host.send(:provider_bind_root, entry, [slug, root]) }
          assert_equal(before, File.binread(state_path), fault.inspect)
        end
        assert_equal(seal, File.binread(path + '.evidence'), 'creation changed sealed history')
      end
    end
  ensure
    DevWorkspaceHost.send(:remove_const, :RUNTIME_CONTRACT)
    DevWorkspaceHost.const_set(:RUNTIME_CONTRACT, original_contract)
  end

  def test_bound_fork_retention_reaches_actual_prepare_and_candidate_barriers_first
    %w[active archive-only state-only-pending state-only-completed state-only-retained].each do |kind|
      with_transition_host do |host, paths|
        entry = host.send(:registry).entries.first
        workspace, candidate = entry.fetch('root'), host.candidate
        catalog = {'digest' => 'a' * 64, 'catalog' => {'schema' => 1, 'initialProvider' => 'openai',
          'providers' => [{'id' => 'openai', 'label' => 'OpenAI', 'kind' => 'subscription'}]}}
        host.define_singleton_method(:provider_catalog) { catalog }
        host.send(:root_codex, paths.fetch(:old_codex), paths.fetch(:current_root))
        prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])
        profile = host.instance_variable_get(:@profile)
        FileUtils.mkdir_p(File.dirname(profile))
        File.symlink(host.send(:package_root), profile)
        contract_path = File.join(candidate, 'share/workspace-portal/runtime-contract.json')
        base = JSON.parse(File.read(contract_path)).merge('codexProviderScopedStateSchema' => 2,
          'codexProviderScopedTransitionPolicy' => 1, 'codexProviderForkCreationPolicy' => 1)
        socket = host.send(:instance_runtime, entry).fetch(:codex)
        incarnation = 'b' * 64
        state = {'schema' => 3, 'workspace' => entry.fetch('name'), 'root' => workspace, 'socket' => socket,
          'active' => 'openai', 'bindingRevision' => 1, 'bindings' => {
            'source' => {'rootThreadId' => 'origin', 'incarnation' => incarnation, 'revision' => 1,
              'conversations' => {'origin' => {'member' => 'lead', 'threadId' => 'origin', 'provider' => 'openai'}}}}}
        state_path = host.send(:provider_state_path, entry)
        FileUtils.mkdir_p(File.dirname(state_path), mode: 0700)
        File.write(state_path, JSON.generate(state), mode: 'w', perm: 0600)
        retained = [state_path]
        unless kind.start_with?('state-only')
          area = kind == 'active' ? 'work' : 'archive'
          path = File.join(workspace, area, 'source', 'portal.yml')
          FileUtils.mkdir_p(File.dirname(path))
          manifest = {'schema' => 6, 'slug' => 'source', 'repositories' => [], 'artifacts' => [],
            'codex' => {'thread_id' => 'origin', 'socket_path' => socket, 'client_version' => '0.172.0',
              'binding_schema' => 3, 'binding_origin_schema' => 1}}
          manifest.merge!('archive_operation_id' => 'c' * 64, 'finalized_at' => '2026-11-25T12:00:00Z') if area == 'archive'
          File.write(path, YAML.dump(manifest)); retained << path
        end
        source_roster = {'schema' => 1, 'workspace' => workspace, 'slug' => 'source', 'rootThreadId' => 'origin',
          'revision' => 1, 'createdAt' => '2026-11-25T12:00:00Z', 'updatedAt' => '2026-11-25T12:00:00Z', 'members' => []}
        roster_digest = Digest::SHA256.hexdigest(JSON.generate(source_roster))
        capture = {'incarnation' => incarnation, 'revision' => 1, 'threadId' => 'origin', 'rosterDigest' => roster_digest, 'members' => []}
        receipt = legacy_portal_creation_receipt(workspace, 'destination', 'd' * 64)
        receipt['request'].delete('goal')
        receipt['request'].merge!('kind' => 'fork', 'source' => 'source', 'sourceThreadId' => 'origin',
          'sourceIdentity' => 'e' * 64, 'sourceFork' => capture)
        receipt['state'] = kind.end_with?('pending') ? 'failed' : 'ready'
        creations = File.join(host.instance_variable_get(:@state), 'portal',
          "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}", 'creations')
        FileUtils.mkdir_p(creations, mode: 0700)
        receipt_path = File.join(creations, 'destination.json')
        File.write(receipt_path, JSON.generate(receipt), mode: 'w', perm: 0600); retained << receipt_path
        if kind.end_with?('pending') || kind.end_with?('completed')
          path = File.join(workspace, 'worktrees', '.locks', 'destination.fork.json')
          FileUtils.mkdir_p(File.dirname(path))
          journal = {'schema' => 1, 'slug' => 'destination', 'source_slug' => 'source', 'source_thread_id' => 'origin',
            'model' => nil, 'effort' => nil, 'requested_model' => nil, 'requested_effort' => nil, 'state' => 'creating',
            'tmux_identity' => 'f' * 64, 'source_fork' => capture,
            'root_fork' => kind.end_with?('pending') ? {'state' => 'intent'} : {'state' => 'known', 'threadId' => 'destination-root'}}
          File.write(path, JSON.generate(journal), mode: 'w', perm: 0600); retained << path
        else
          # Retained destination snapshot after ordinary outer-journal retirement.
          directory = File.join(host.instance_variable_get(:@state), 'codex-teams',
            "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}")
          FileUtils.mkdir_p(directory, mode: 0700)
          path = File.join(directory, 'destination.json')
          snapshot = source_roster.merge('slug' => 'destination', 'rootThreadId' => 'destination-root',
            'forkSource' => {'workspace' => workspace, 'slug' => 'source', 'rootThreadId' => 'origin',
              'sourceNativeThreadId' => 'origin', 'revision' => 1, 'digest' => roster_digest, 'members' => []})
          File.write(path, JSON.generate(snapshot), mode: 'w', perm: 0600); retained << path
        end
        before = retained.to_h { |path| [path, File.binread(path)] }
        token = host.send(:profile_link_token)
        host.events.clear
        compatibility = host.method(:require_compatible_provider_state!)
        observed = []
        host.define_singleton_method(:require_compatible_provider_state!) do |package|
          path = send(:transition_lock_file)
          FileUtils.mkdir_p(File.dirname(path))
          File.open(path, File::RDWR | File::CREAT, 0600) { |probe| observed << !probe.flock(File::LOCK_SH | File::LOCK_NB) }
          compatibility.call(package)
        end
        operations = [
          -> { host.send(:prepare_profile, ['--source', paths.fetch(:source)]) },
          -> { host.send(:with_transition_lock) { host.send(:activate_candidate, candidate, prepared:) } }
        ]
        operations.each_with_index do |operation, index|
          File.write(contract_path, JSON.generate(base))
          error = assert_raises(DevWorkspaceHost::Error, &operation)
          assert_includes error.message, 'preserve Codex conversation bindings', kind
          assert_equal(index == 1, observed.last, 'activation must repeat under real transition EX')
          token.nil? ? assert_nil(host.send(:profile_link_token)) : assert_equal(token, host.send(:profile_link_token))
          before.each { |path, bytes| assert_equal(bytes, File.binread(path), kind) }
          refute(host.events.any? { |event| %i[profile_set sessions_quiesced configured consumers_restarted].include?(event.first) })
        end
        # The package owner reads retained bindings without enabling ordinary commands.
        File.write(contract_path, JSON.generate(base.merge('codexProviderBindingStateSchema' => 3,
          'codexProviderForkTransitionPolicy' => 1, 'codexRuntimeAuthoritySchema' => 3)))
        host.send(:require_compatible_provider_state!, candidate)
        host.team_preflight_output = JSON.generate('schema' => 1, 'required' => false, 'sessions' => [])
        if kind.end_with?('pending') || kind.end_with?('completed')
          operations.each do |operation|
            error = assert_raises(DevWorkspaceHost::Error, &operation)
            assert_includes(error.message, 'unfinished session operations')
            before.each { |path, bytes| assert_equal(bytes, File.binread(path), kind) }
          end
        else
          prepared = host.send(:prepare_profile, ['--source', paths.fetch(:source)])
          host.send(:with_transition_lock) { host.send(:activate_candidate, candidate, prepared:) }
          assert_equal(candidate, File.realpath(profile))
          before.each { |path, bytes| assert_equal(bytes, File.binread(path), kind) }
        end
        assert_equal(3, host.send(:provider_state, entry).fetch('schema'))
      end
    end
  end
end
