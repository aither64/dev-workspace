# frozen_string_literal: true

require_relative '../support/dev_session_test_case'

class DevSessionTest < Minitest::Test
  def test_snajpagent_delete_reuses_metadata_and_keeps_private_custody
    assert_managed_delete_retains_selectors(cohort: false)
  end

  def test_snajpagent_team_delete_keeps_original_selector_and_moves_revoked_roster
    assert_managed_delete_retains_selectors(cohort: true)
  end

  def test_snajpagent_live_delete_after_revive_preserves_invocation_chain
    assert_managed_delete_retains_selectors(cohort: true, resumed: true)
    assert_managed_delete_retains_selectors(cohort: true, resumed: :legacy)
    assert_managed_delete_retains_selectors(cohort: false, resumed: :legacy)
  end

  def test_snajpagent_large_cohort_removal_recovers_the_pretty_metadata
    assert_managed_delete_retains_selectors(cohort: true, resumed: true, archive_width: 68_875)
  end

  def test_snajpagent_delete_after_cold_resume_preserves_completed_arm
    assert_managed_delete_retains_selectors(cohort: true, resumed: :cold, archive_width: 68_875)
    assert_managed_delete_retains_selectors(cohort: false, kind: 'fork', archived: true, resumed: :cold)
  end

  def test_snajpagent_delete_rejects_mismatched_cold_continuations
    %i[cold_old_schema cold_changed_source missing_resume].each do |invalid|
      assert_managed_delete_retains_selectors(cohort: false, kind: 'fork', archived: true, resumed: :cold, invalid:)
    end
  end

  def test_snajpagent_delete_rejects_invalid_completed_cold_links
    %i[cold_crossed_operation cold_bad_digest cold_extra_key cold_both_links].each do |invalid|
      assert_managed_delete_retains_selectors(cohort: false, kind: 'fork', archived: true, resumed: :cold, invalid:)
    end
  end

  def test_snajpagent_delete_after_update_preserves_completed_arm
    assert_managed_delete_retains_selectors(cohort: true, resumed: :update)
    assert_managed_delete_retains_selectors(cohort: false, archived: true, resumed: :update)
  end

  def test_snajpagent_delete_rejects_crossed_update_and_legacy_schema
    %i[cold_crossed_operation cold_bad_digest cold_extra_key cold_both_links cold_old_schema cold_changed_source].each do |invalid|
      assert_managed_delete_retains_selectors(cohort: false, archived: true, resumed: :update, invalid:)
    end
    assert_managed_delete_retains_selectors(cohort: false, kind: 'fork', archived: true, resumed: :update, invalid: :update_fork)
  end

  def test_failed_creation_recovery_skips_large_managed_removal_for_same_slug
    assert_managed_delete_retains_selectors(cohort: true, resumed: true, archive_width: 68_875) do |runner, workspace, slug, recovery|
      managed_path = File.join(recovery, 'recovery.json')
      managed_bytes = File.binread(managed_path)
      epoch = runner.send(:completed_removal_history, slug)
      assert_nil(runner.send(:failed_creation_delete_removal, slug, epoch:))

      current = File.join(File.dirname(recovery), "20260607T010203.000000Z-#{slug}-1")
      Dir.mkdir(current, 0o700)
      Dir.mkdir(File.join(current, 'work'), 0o700)
      marker = {
        'schema' => 1, 'workspace' => workspace, 'slug' => slug, 'recovery' => current,
        'operation_id' => 'f' * 64, 'state' => 'removed', 'phase' => 'removed',
        'tracking' => 'work', 'force' => false, 'created_at' => '2026-06-07T01:02:00Z',
        'removed_at' => '2026-06-07T01:02:03Z'
      }
      path = File.join(current, 'recovery.json')
      bytes = JSON.generate(marker) + "\n"
      File.write(path, bytes, perm: 0o600)
      assert_equal(marker, runner.send(:failed_creation_delete_removal, slug, epoch:))
      assert_equal(managed_bytes, File.binread(managed_path))
      assert_equal(bytes, File.binread(path))
      assert_nil(runner.send(:failed_creation_delete_removal, slug, epoch: '0' * 64))

      File.open(path, 'a') { |file| file.write(' ' * DevSession::AUTHORITY_MAX_SIZE) }
      assert_raises(DevSession::Error) { runner.send(:failed_creation_delete_removal, slug, epoch:) }
      File.write(path, bytes)

      saved_path = managed_path + '.saved'
      File.rename(managed_path, saved_path)
      File.symlink(saved_path, managed_path)
      error = assert_raises(DevSession::Error) { runner.send(:failed_creation_delete_removal, slug, epoch:) }
      assert_match(/completed removal receipt is a symlink/, error.message)
      File.rename(saved_path, managed_path)

      foreign = File.join(File.dirname(recovery), "20260608T010203.000000Z-#{slug}-1")
      Dir.mkdir(foreign, 0o700)
      File.write(File.join(foreign, 'recovery.json'), managed_bytes, perm: 0o600)
      error = assert_raises(DevSession::Error) { runner.send(:failed_creation_delete_removal, slug, epoch:) }
      assert_match(/completed removal receipt has a different recovery target/, error.message)
      assert_equal(managed_bytes, File.binread(managed_path))
    end
  end

  def test_snajpagent_fork_delete_requires_absence_in_original_and_retired_selectors
    assert_managed_delete_retains_selectors(cohort: false, kind: 'fork')
  end

  def test_snajpagent_archived_fork_delete_preserves_the_original_archive_selector
    assert_managed_delete_retains_selectors(cohort: false, kind: 'fork', archived: true)
    assert_managed_delete_retains_selectors(cohort: false, kind: 'fork', archived: true, resumed: true)
  end

  def test_snajpagent_whole_fork_delete_recovers_exact_child_selectors
    assert_managed_delete_retains_selectors(cohort: false, kind: 'fork', whole_fork: true)
    assert_managed_delete_retains_selectors(cohort: true, kind: 'fork', whole_fork: true, archived: true, resumed: true)
    assert_managed_delete_retains_selectors(cohort: true, kind: 'fork', whole_fork: true, resumed: :cold)
  end

  def test_snajpagent_whole_fork_delete_refuses_crossed_or_replayed_seed
    %i[crossed_role crossed_seed replayed_seed cold_changed_source].each do |invalid|
      assert_managed_delete_retains_selectors(cohort: true, kind: 'fork', whole_fork: true, resumed: :cold, invalid:)
    end
  end

  def test_snajpagent_archived_new_delete_preserves_original_input
    assert_managed_delete_retains_selectors(cohort: false, archived: true)
  end

  def test_snajpagent_delete_rejects_unproved_resume_continuations
    %i[stale_resume pending_resume missing_resume invalid_resume_schema unproved_resume].each do |invalid|
      assert_managed_delete_retains_selectors(cohort: false, kind: 'fork', archived: true, resumed: true, invalid:)
    end
  end

  def test_snajpagent_plan_delete_keeps_the_original_input
    assert_managed_delete_retains_selectors(cohort: false, kind: 'plan')
  end

  def test_snajpagent_delete_rejects_missing_input_and_crossed_origin
    assert_managed_delete_retains_selectors(cohort: false, kind: 'new', invalid: :missing_input)
    assert_managed_delete_retains_selectors(cohort: false, kind: 'plan', invalid: :missing_input)
    assert_managed_delete_retains_selectors(cohort: false, kind: 'fork', invalid: :fork_source)
    assert_managed_delete_retains_selectors(cohort: false, kind: 'fork', invalid: :operation)
    assert_managed_delete_retains_selectors(cohort: false, kind: 'fork', invalid: :phase)
    assert_managed_delete_retains_selectors(cohort: false, kind: 'fork', invalid: :schema)
  end

  def test_snajpagent_cohort_capacity_holds_before_the_lifecycle_fence
    with_workspace do |workspace|
      slug = '2026-06-06-managed-delete'
      runner = runner_for(workspace, authority_dir: File.join(workspace, 'authority'))
      sample = {'schema' => 4, 'phase' => 'sampled', 'sample' => {'journal' => {}},
                'cohort' => {'members' => [{'sampled' => {}}], 'irc' => {'state' => 'enabled'}}}
      limit = DevSession::AUTHORITY_MAX_SIZE
      removal = {'snajpagent' => sample, 'worktrees' => ['a' * (limit - 4096)]}
      error = assert_raises(DevSession::Error) { runner.send(:write_removal_journal!, slug, removal) }
      assert_equal('managed snajpagent archive evidence exceeds its bound', error.message)
      refute(File.exist?(runner.send(:lifecycle_journal_file, slug, 'delete')))
    end
  end

  def assert_managed_delete_retains_selectors(cohort:, resumed: false, kind: 'new', invalid: nil, archived: false, whole_fork: false,
                                             upload_command: nil, state_home: nil, archive_width: nil)
    with_workspace do |workspace|
      slug = '2026-06-06-managed-delete'
      operation = 'a' * 64
      authority = File.join(workspace, 'authority')
      state_home ||= File.join(workspace, '.xdg-state')
      runner = runner_for(workspace, authority_dir: authority, env: {'XDG_STATE_HOME' => state_home})
      runner.ensure_tracking_files(slug)
      tracking = File.join(workspace, 'work', slug)
      if archived
        archive_operation = '8' * 64
        set_lifecycle(workspace, slug, 'archived')
        destination = File.join(workspace, 'archive', slug)
        FileUtils.mkdir_p(File.dirname(destination))
        File.rename(tracking, destination)
        Dir.rmdir(File.join(workspace, 'worktrees', slug))
        tracking = destination
      end
      fork = kind == 'fork'
      caption = kind == 'new' ? '' : 'Approved Plan body'
      input_operation = '4' * 32
      initial_sequence = fork ? 2 : 7
      source = '2026-06-05-fork-parent'
      if whole_fork
        source_plan = File.join(workspace, 'work', source, 'plan.md')
        FileUtils.mkdir_p(File.dirname(source_plan))
        File.write(source_plan, 'retained source plan')
      end
      lead = '1' * 32
      manifest = {
        'schema' => 8, 'slug' => slug, 'backend' => {'kind' => 'snajpagent', 'contract' => 1, 'session_incarnation' => 'b' * 64},
        'repositories' => [], 'creation' => {'state' => 'ready'}
      }
      if fork
        manifest['forked_from'] = invalid == :fork_source ? '2026-06-05-different-parent' : source
      else
        manifest.fetch('creation').merge!('goal_sha256' => Digest::SHA256.hexdigest(caption), 'initial_goal_sent' => true)
      end
      if archived
        manifest.merge!('archive_operation_id' => archive_operation, 'finalized_at' => '2026-06-06T00:00:00Z')
      end
      manifest_path = File.join(tracking, 'portal.yml')
      File.write(manifest_path, YAML.dump(manifest))
      digest = Digest::SHA256.file(manifest_path).hexdigest
      state = File.join(state_home, 'dev-workspaces')
      receipt_id = 'c' * 64
      request = {'backend' => 'snajpagent', 'slug' => slug, 'kind' => kind, 'automaticGoal' => kind == 'new'}
      spec = {'receipt_id' => receipt_id, 'lead_incarnation' => 'd' * 64, 'initial_operation_id' => input_operation, 'worker' => {}}
      continuation = {'schema' => 1, 'spec' => spec, 'owner' => {'SessionID' => lead, 'InstanceID' => '3' * 32}}
      if fork
        seed = {'child' => lead, 'operation' => input_operation}
        if whole_fork
          app = '/nix/store/' + 'a' * 32 + '-qualified-fork'
          create_role = lambda do |address, child, origin, rows|
            seed = {'child' => child, 'source' => origin, 'watermark' => {'seq' => 3, 'end' => 128, 'sha256' => 'f' * 64},
                    'operation' => input_operation, 'address' => address, 'rows' => rows}
            wire = JSON.generate({'version' => 3}.merge(seed))
            {'seed' => seed, 'ref' => seed.reject { |key, _| key == 'rows' }.merge('bytes' => wire.bytesize, 'sha256' => Digest::SHA256.hexdigest(wire))}
          end
          roles = [create_role.call('lead', lead, '5' * 32, [{'role' => 'assistant', 'text' => 'inherited row'}])]
          roles << create_role.call('implementer0', '2' * 32, '6' * 32, []) if cohort
          request['wholeFork'] = {'sourceSlug' => source, 'destinationApp' => app, 'roles' => roles}
          spec['descriptor'] = {'app_store_path' => app}
          lead_ref = roles.first.fetch('ref')
          spec.fetch('worker').merge!('fork_role' => lead_ref, 'managed_new_v1' => lead_ref.fetch('sha256'))
          spec['worker']['fork_role'] = lead_ref.merge('child' => '7' * 32) if invalid == :crossed_role
          roles.first['seed']['rows'] = [{'role' => 'assistant', 'text' => 'changed inherited row'}] if invalid == :crossed_seed
        else
          request['fork'] = {'sourceSlug' => source, 'seed' => seed}
          spec['worker']['fork'] = seed
        end
        continuation['phase'] = invalid == :phase ? 'input-proved' : 'fork-proved'
      else
        request['initialInput'] = {'text' => caption, 'operationId' => input_operation}
        request['initialInput']['attachmentIds'] = ['fixture-upload'] if kind == 'new'
        request['plan'] = {'sourceSlug' => source} if kind == 'plan'
        continuation['phase'] = 'input-proved'
        continuation['input'] = {'RequestID' => input_operation, 'Sequence' => initial_sequence, 'Status' => 'committed', 'Event' => 'input_received'}
      end
      receipt = {'schema' => {'new' => 6, 'fork' => 7, 'plan' => 8}.fetch(kind), 'workspace' => workspace, 'receiptId' => receipt_id,
                 'request' => request, 'snajpagent' => {'backendContract' => 1, 'sessionIncarnation' => 'b' * 64, 'leadIncarnation' => 'd' * 64}}
      receipt['schema'] = 10 if whole_fork
      receipt['schema'] = 7.0 if invalid == :schema
      receipt_bytes = JSON.generate(receipt) + "\n"
      sample = {
        'schema' => 1, 'phase' => 'sampled', 'operation_id' => archive_operation || operation, 'prepare' => {'Generation' => 0},
        'sample' => {'target' => {'session' => {'Workspace' => workspace, 'Slug' => slug, 'Incarnation' => 'b' * 64}},
                     'receipt_id' => receipt_id, 'receipt_sha256' => Digest::SHA256.hexdigest(receipt_bytes),
                     'lead_incarnation' => 'd' * 64, 'journal' => {}, 'initial_seq' => initial_sequence,
                     'initial_request_id' => invalid == :operation ? '5' * 32 : input_operation}
      }
      if cohort
        original_roster = JSON.generate({'schema' => 6, 'irc' => {'state' => 'enabled'}}) + "\n"
        revoked_roster = JSON.generate({'schema' => 6, 'irc' => {'state' => 'revoked'}}) + "\n"
        sample['schema'] = 4
        sample['cohort'] = {'roster_sha256' => Digest::SHA256.hexdigest(original_roster.chomp),
                            'irc' => {'state' => 'enabled'}, 'members' => [{'sampled' => {}}]}
      end
      if resumed
        sample['schema'] = 5
        sample['sample']['owner'] = {'SessionID' => lead, 'InstanceID' => '4' * 32}
        sample['sample']['worker'] = {'worker' => {'request_id' => 'fixture'}, 'host' => {'version' => 1}}
        resume_request = {'operation_id' => 'b' * 64, 'spec' => {}}
        resume_request['cohort'] = {'members' => [{}]} if cohort
        if whole_fork
          successor = {'action' => 'resume', 'session_id' => lead, 'managed_new_v1' => lead_ref.fetch('sha256')}
          successor['fork_role'] = lead_ref if invalid == :replayed_seed
          resume_request['spec'] = {'descriptor' => spec.fetch('descriptor'), 'worker' => successor}
          if cohort
            peer = {'action' => 'resume', 'member' => 'implementer0', 'session_id' => '2' * 32}
            resume_request['cohort']['members'] = [{'request' => peer, 'first_input' => {'RequestID' => '', 'Status' => '', 'Sequence' => 0, 'Event' => ''}}]
          end
        end
        source_kind = resumed == :update ? 'update' : 'cold'
        if %i[cold update].include?(resumed)
          link = {'operation_id' => resume_request.fetch('operation_id'), 'source_sha256' => 'e' * 64}
          link['operation_id'] = 'f' * 64 if invalid == :cold_crossed_operation
          link['source_sha256'] = 'E' * 64 if invalid == :cold_bad_digest
          link['extra'] = 'f' * 64 if invalid == :cold_extra_key
          resume_request[source_kind] = link
        end
        if resumed == true || invalid == :cold_both_links
          resume_request['archive'] = {'archive_operation' => 'c' * 64, 'archive_sha256' => 'd' * 64}
        end
        completed_resume = {
          'request' => resume_request, 'phase' => cohort ? 'ready' : 'lead-proved',
          'host' => {}, 'running' => {}, 'supervisor' => sample.dig('sample', 'worker', 'host'),
          'worker' => sample.dig('sample', 'worker', 'worker'), 'owner' => sample.dig('sample', 'owner')
        }
        completed_resume['members'] = [{'worker' => {}, 'ready' => {}}] if cohort
        sample['completed_resume'] = completed_resume
        continuation['schema'] = cohort ? 3 : 2
        continuation['schema'] = 4 if resume_request.key?('archive')
        continuation['schema'] = 5 if resume_request.key?('cold')
        continuation['schema'] = 6 if resume_request.key?('update')
        continuation['resume'] = completed_resume.dup
        case invalid
        when :stale_resume
          continuation['resume']['request'] = resume_request.merge('operation_id' => 'f' * 64)
        when :cold_changed_source
          continuation['resume']['request'] = resume_request.merge(source_kind => link.merge('source_sha256' => 'f' * 64))
        when :cold_old_schema
          continuation['schema'] = 4
        when :pending_resume
          continuation['resume']['phase'] = 'worker-issued'
        when :missing_resume
          continuation.delete('resume')
        when :invalid_resume_schema
          continuation['schema'] = 1
        when :unproved_resume
          sample.delete('completed_resume')
          sample['schema'] = 1
          continuation['schema'] = 1
        end
      end
      if archived
        sample.merge!('phase' => 'drained', 'prepare' => {'Generation' => 7}, 'receipt' => {}, 'drained' => {})
        sample.fetch('cohort')['final'] = {'roster_sha256' => Digest::SHA256.hexdigest(revoked_roster.chomp)} if cohort
      end
      paths = runner.send(:snajpagent_removal_paths, slug, {'snajpagent' => sample, 'snajpagent_tracking' => {},
                                                          'snajpagent_archive_operation' => archive_operation})
      binding = {
        'schema' => 1, 'workspace' => workspace, 'slug' => slug, 'backend' => 'snajpagent', 'backend_contract' => 1,
        'session_incarnation' => 'b' * 64, 'creation_receipt_id' => receipt_id, 'revision' => 3, 'state' => 'ready',
        'conversations' => [{'address' => 'lead', 'incarnation' => 'd' * 64, 'native_id' => '1' * 32, 'state' => 'ready'}]
      }
      if cohort
        binding['revision'] = 5
        binding['conversations'] << {'address' => 'implementer0', 'incarnation' => '9' * 64, 'native_id' => '2' * 32, 'state' => 'ready'}
      end
      binding_bytes = JSON.generate(binding)
      sample.fetch('sample').fetch('target').merge!(
        'binding_revision' => binding.fetch('revision'), 'binding_digest' => Digest::SHA256.hexdigest(binding_bytes)
      )
      sample.fetch('sample')['owner'] ||= {'SessionID' => invalid == :upload_owner ? '5' * 32 : lead}
      if archive_width
        spec = sample['completed_resume']['request']['spec']
        spec['fixture_context'] = ''
        spec['fixture_context'] = 'x' * (archive_width - JSON.generate(sample).bytesize - 1)
        assert_equal(archive_width, JSON.generate(sample).bytesize + 1)
      end
      expected = {'creation' => receipt_bytes, 'binding' => binding_bytes + "\n", 'continuation' => JSON.generate(continuation)}
      expected['input'] = '{}' unless fork || invalid == :missing_input
      expected['roster'] = archived ? revoked_roster : original_roster if cohort
      expected['archive'] = JSON.generate(sample) if archived
      expected.each do |name, bytes|
        FileUtils.mkdir_p(File.dirname(paths.fetch(name)), mode: 0700)
        File.write(paths.fetch(name), bytes, perm: 0600)
      end
      shared = File.join(state, 'shared-delivery')
      File.write(shared, 'retained workspace claim')
      calls = []
      runner.define_singleton_method(:snajpagent_archive_command) do |action, target, id, archived_from:|
        raise 'foreign managed removal' unless target == slug && id == operation && archived_from == archive_operation
        calls << action
        if action == 'delete-preflight'
          sample
        else
          saved = load_removal_journal(slug)
          raise 'effect before durable removal' unless saved['phase'] == 'thread_retiring' && saved.fetch('snajpagent') == sample
          drained = sample.merge('phase' => 'drained', 'prepare' => {'Generation' => 7}, 'receipt' => {}, 'drained' => {})
          if cohort
            File.write(paths.fetch('roster'), revoked_roster, perm: 0600)
            drained['cohort'] = sample.fetch('cohort').merge('final' => {'roster_sha256' => Digest::SHA256.hexdigest(revoked_roster.chomp)})
          end
          drained
        end
      end
      if upload_command
        runner.define_singleton_method(:remove_session_uploads!) do |target, removal|
          previous = @portal_command
          @portal_command = upload_command
          super(target, removal)
        ensure
          @portal_command = previous
        end
      end
      runner.define_singleton_method(:retire_portal_thread!) { |*| raise 'selected Codex retirement' }
      runner.define_singleton_method(:write_removal_journal!) do |*args|
        if calls == ['delete-preflight'] && !@test_removal_interrupted
          @test_removal_interrupted = true
          raise DevSession::Error, 'fixture interrupted after metadata sync'
        end
        super(*args)
      end

      confirmation = runner.delete_confirmation_target(slug)
      delete = -> { runner.delete(slug, as_is: true, force: false, operation_id: operation, confirmed_target: confirmation) }
      if invalid && invalid != :upload_owner
        error = assert_raises(DevSession::Error, &delete)
        expected_error = case invalid
                         when :missing_input then 'managed snajpagent deletion is missing original custody'
                         when :fork_source, :schema then 'managed snajpagent deletion target changed'
                         else 'invalid managed snajpagent removal evidence'
                         end
        assert_equal(expected_error, error.message)
        assert_equal(['delete-preflight'], calls)
        assert(File.exist?(manifest_path))
        refute(File.exist?(runner.send(:lifecycle_journal_file, slug, 'delete')))
        next
      end
      assert_equal('fixture interrupted after metadata sync',
        assert_raises(DevSession::Error) { runner.delete(slug, as_is: true, force: false, operation_id: operation, confirmed_target: confirmation) }.message)
      recoveries = Dir.glob(File.join(runner.send(:removal_recovery_root_path), "*-#{slug}-*"))
      assert_equal(1, recoveries.length)
      recovery = recoveries.fetch(0)
      assert_operator(File.size(File.join(recovery, 'recovery.json')), :>, DevSession::AUTHORITY_MAX_SIZE) if archive_width
      assert_equal(sample.fetch('phase'), JSON.parse(File.read(File.join(recovery, 'recovery.json'))).dig('snajpagent', 'phase'))
      refute(File.exist?(runner.send(:lifecycle_journal_file, slug, 'delete')))
      assert_raises(DevSession::Error) { runner.delete(slug, as_is: true, force: false, operation_id: 'f' * 64) }
      assert_equal(['delete-preflight'], calls)

      if fork
        runner.define_singleton_method(:move_to_removal_recovery!) do |source_path, destination, name|
          super(source_path, destination, name)
          if name == 'creation.json' && File.basename(destination) == 'snajpagent-selectors' && !@test_selectors_interrupted
            @test_selectors_interrupted = true
            raise DevSession::Error, 'fixture interrupted during selector move'
          end
        end
        assert_equal('fixture interrupted during selector move', assert_raises(DevSession::Error, &delete).message)
        assert(File.exist?(File.join(recovery, 'snajpagent-selectors', 'creation.json')))
        assert(File.exist?(paths.fetch('continuation')))
        [paths.fetch('input'), File.join(recovery, 'snajpagent-selectors', 'input.json')].each do |stray|
          File.write(stray, '{}', perm: 0600)
          assert_raises(DevSession::Error, &delete)
          assert(File.exist?(paths.fetch('continuation')))
          File.unlink(stray)
        end
      end
      if upload_command
        if invalid == :upload_owner
          error = assert_raises(DevSession::Error, &delete)
          assert_equal('invalid managed snajpagent removal evidence', error.message)
        else
          error = assert_raises(DevSession::CommandError, &delete)
          assert_equal(9, error.status.exitstatus, error.message)
        end
        pending = JSON.parse(File.read(runner.send(:lifecycle_journal_file, slug, 'delete')))
        assert_equal('tracking_committed', pending.fetch('phase'))
        refute(File.exist?(tracking))
        assert_equal(digest, Digest::SHA256.file(File.join(recovery, pending.fetch('tracking'), 'portal.yml')).hexdigest)
        assert_equal(%w[delete-preflight delete-continue], calls)
        next if invalid == :upload_owner
      end
      delete.call
      assert_equal(%w[delete-preflight delete-continue], calls)
      marker = JSON.parse(File.read(File.join(recovery, 'recovery.json')))
      assert_equal([3, 'removed', operation], marker.values_at('schema', 'phase', 'operation_id'))
      assert_equal(sample.fetch('completed_resume'), marker.dig('snajpagent', 'completed_resume')) if resumed
      assert_equal(digest, Digest::SHA256.file(File.join(recovery, archived ? 'archive' : 'work', 'portal.yml')).hexdigest)
      if cohort
        expected_digest = archived ? sample.dig('cohort', 'final', 'roster_sha256') : sample.dig('cohort', 'roster_sha256')
        assert_equal(expected_digest, marker.dig('snajpagent_selectors', 'roster'))
        expected['roster'] = revoked_roster
      end
      expected.each do |name, bytes|
        refute(File.exist?(paths.fetch(name)))
        assert_equal(bytes, File.binread(File.join(recovery, 'snajpagent-selectors', name + '.json')))
      end
      assert_equal('retained workspace claim', File.read(shared))
      assert_equal('retained source plan', File.read(source_plan)) if whole_fork
      assert_equal(Digest::SHA256.hexdigest(operation), runner.send(:completed_removal_history, slug))
      yield runner, workspace, slug, recovery if block_given?
      if resumed && archived
        moved = File.join(recovery, 'snajpagent-selectors', 'continuation.json')
        stale = continuation.merge('resume' => continuation.fetch('resume').merge('phase' => 'worker-issued'))
        stale_bytes = JSON.generate(stale)
        File.write(moved, stale_bytes)
        marker.fetch('snajpagent_selectors')['continuation'] = Digest::SHA256.hexdigest(stale_bytes)
        error = assert_raises(DevSession::Error) { runner.send(:verify_completed_snajpagent_removal!, slug, marker) }
        assert_equal('invalid managed snajpagent removal evidence', error.message)
        File.write(moved, expected.fetch('continuation'))
      end
      if fork
        refute(marker.fetch('snajpagent_selectors').key?('input'))
        stray = File.join(recovery, 'snajpagent-selectors', 'input.json')
        File.write(stray, '{}', perm: 0600)
        assert_raises(DevSession::Error) { runner.send(:completed_removal_history, slug) }
      elsif kind == 'plan'
        File.unlink(File.join(recovery, 'snajpagent-selectors', 'input.json'))
        assert_raises(DevSession::Error) { runner.send(:completed_removal_history, slug) }
      end
    end
  end

  def test_delete_completed_monitor_uses_ordinary_retirement_order
    with_workspace do |workspace|
      slug = '2026-06-06-monitor-delete'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      calls = []
      # Core Go tests supply real terminal/joined and delivery proof. This
      # adapter records the ordinary Ruby deletion consumer and journal order.
      runner.define_singleton_method(:sync_monitor_lifecycle!) do |selected, action|
        raise 'wrong monitor owner' unless selected == slug
        journal = lifecycle_journal_file(slug, 'delete')
        raise 'readiness published a journal' if action == 'require-idle' && File.exist?(journal)
        raise 'retirement lacks delete authority' if action != 'require-idle' && !File.exist?(journal)
        calls << action
      end
      runner.delete(slug, as_is: true, force: false)
      assert_equal(%w[require-idle revoke archive], calls)
      refute(File.exist?(File.join(workspace, 'work', slug)))
      recovery = removal_recovery(workspace, slug)
      assert_equal('removed', JSON.parse(File.read(File.join(recovery, 'recovery.json')))['state'])
      refute(File.exist?(File.join(workspace, 'archive', slug)))
    end
  end

  def test_delete_monitor_refusal_precedes_journal_and_cleanup
    %w[live unknown].each do |reason|
      with_workspace do |workspace|
        slug = '2026-06-06-monitor-delete'
        runner = runner_for(workspace)
        runner.ensure_tracking_files(slug)
        calls = []
        runner.define_singleton_method(:sync_monitor_lifecycle!) do |_selected, action|
          calls << action
          raise DevSession::Error, "monitor local effects are #{reason}"
        end
        runner.define_singleton_method(:prepare_removal!) { |*| raise 'refusal reached removal publication' }
        runner.define_singleton_method(:quiesce_native_client!) { |*| raise 'refusal reached native shutdown' }
        error = assert_raises(DevSession::Error) { runner.delete(slug, as_is: true, force: false) }
        assert_includes(error.message, reason)
        assert_equal(['require-idle'], calls)
        refute(File.exist?(runner.send(:lifecycle_journal_file, slug, 'delete')))
        assert(File.directory?(File.join(workspace, 'work', slug)))
      end
    end
  end

  def test_remove_discards_session_to_private_recovery_and_keeps_branch
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')

      runner = runner_for(workspace)
      runner.worktree_add(
        'demo',
        'sample',
        as_is: false,
        name: nil,
        branch: nil,
        base: 'master',
        fetch: false
      )

      slug = '2026-06-06-demo'
      runner.delete('demo', as_is: false, force: false)

      refute(File.exist?(File.join(workspace, 'worktrees', slug)))
      refute(File.exist?(File.join(workspace, 'work', slug)))
      recovery = removal_recovery(workspace, slug)
      assert(File.exist?(File.join(recovery, 'work', 'plan.md')))
      assert_equal('removed', JSON.parse(File.read(File.join(recovery, 'recovery.json')))['state'])
      assert_git_success(
        'git',
        "--git-dir=#{File.join(workspace, 'repos', 'sample.git')}",
        'show-ref',
        '--verify',
        '--quiet',
        'refs/heads/2026-06-06-demo'
      )
    end
  end

  def test_remove_records_heads_in_recovered_tracking
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.worktree_add(
        'demo',
        'sample',
        as_is: false,
        name: nil,
        branch: nil,
        base: 'master',
        fetch: false
      )
      path = File.join(workspace, 'worktrees', slug, 'sample')
      expected_head = git_capture_success('git', '-C', path, 'rev-parse', 'HEAD').strip

      runner.delete('demo', as_is: false, force: false)
      recovery = removal_recovery(workspace, slug)
      manifest = YAML.safe_load(File.read(File.join(recovery, 'work', 'portal.yml')))
      assert_equal(expected_head, manifest.dig('repositories', 0, 'final_head_sha'))
    end
  end

  def test_finalize_rejects_worktree_swapped_from_another_canonical_repository
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      create_bare_repo(workspace, 'other')
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.worktree_add(
        'demo',
        'sample',
        as_is: false,
        name: nil,
        branch: nil,
        base: 'master',
        fetch: false
      )
      path = File.join(workspace, 'worktrees', slug, 'sample')
      assert_git_success(
        'git',
        "--git-dir=#{File.join(workspace, 'repos', 'sample.git')}",
        'worktree',
        'remove',
        path
      )
      assert_git_success(
        'git',
        "--git-dir=#{File.join(workspace, 'repos', 'other.git')}",
        'worktree',
        'add',
        '-b',
        'replacement',
        path,
        'master'
      )
      commit_tracking(workspace, slug, lifecycle: 'complete')

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, 'demo', as_is: false)
      end
      assert_match(/repository identity does not match/, error.message)
      assert(File.directory?(path))
      refute(File.exist?(File.join(workspace, 'archive', slug)))
    end
  end

  def test_remove_kills_session_after_worktrees_are_removed
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')

      add_runner = runner_for(workspace)
      add_runner.worktree_add(
        'demo',
        'sample',
        as_is: false,
        name: nil,
        branch: nil,
        base: 'master',
        fetch: false
      )

      slug = '2026-06-06-demo'
      path = File.join(workspace, 'worktrees', slug, 'sample')
      tmux = ManagedTmux.new(
        slug,
        workspace:,
        on_kill: lambda {
          refute(File.exist?(path))
          assert(File.exist?(File.join(workspace, 'work', slug)))
        }
      )
      remove_runner = runner_for(workspace, tmux:)

      remove_runner.delete('demo', as_is: false, force: false)

      assert(tmux.killed)
      refute(File.exist?(File.join(workspace, 'worktrees', slug)))
      refute(File.exist?(File.join(workspace, 'work', slug)))
      assert(File.directory?(removal_recovery(workspace, slug)))
    end
  end

  def test_delete_all_is_rejected
    with_workspace do |workspace|
      err = StringIO.new
      status = DevSession::CLI.new(
        ['--workspace', workspace, 'delete', 'demo', '--all'],
        out: StringIO.new,
        err:
      ).run

      assert_equal(1, status)
      assert_match(/invalid option: --all/, err.string)
    end
  end

  def test_delete_yes_bypass_is_rejected
    with_workspace do |workspace|
      runner_for(workspace).ensure_tracking_files('2026-06-06-demo')
      err = StringIO.new
      status = DevSession::CLI.new(
        ['--workspace', workspace, 'delete', '2026-06-06-demo', '--as-is', '--yes'],
        input: StringIO.new,
        out: StringIO.new,
        err:
      ).run

      assert_equal(1, status)
      assert_match(/invalid option: --yes/, err.string)
      assert(File.directory?(File.join(workspace, 'work', '2026-06-06-demo')))
    end
  end

  def test_delete_requires_confirmation_in_noninteractive_cli
    with_workspace do |workspace|
      runner_for(workspace).ensure_tracking_files('2026-06-06-demo')
      err = StringIO.new

      status = DevSession::CLI.new(
        ['--workspace', workspace, 'delete', '2026-06-06-demo', '--as-is'],
        input: StringIO.new,
        out: StringIO.new,
        err:
      ).run

      assert_equal(1, status)
      assert_includes(err.string, 'requires an interactive terminal')
      assert(File.directory?(File.join(workspace, 'work', '2026-06-06-demo')))
    end
  end

  def test_delete_uses_a_simple_interactive_confirmation
    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      tracking = File.join(workspace, 'work', slug)
      state_root = File.join(workspace, '.xdg-state', 'dev-workspaces')
      socket = File.join(workspace, 'absent-codex.sock')
      portal = File.join(workspace, 'confirmation-portal.rb')
      calls = File.join(workspace, 'confirmation-calls.jsonl')
      retire = ['thread', 'retire', '--cwd', tracking, '--socket', socket,
                '--workspace', workspace, '--user-state-root', state_root]
      uploads = ['uploads', 'remove-session', '--workspace', workspace,
                 '--user-state-root', state_root, '--session-slug', slug, '--thread-id', '']
      File.write(portal, <<~RUBY)
        require 'json'
        case ARGV
        when #{retire.inspect}
          journal = JSON.parse(File.read(#{File.join(workspace, 'worktrees', '.locks', "#{slug}.removal.json").dump}))
          abort 'wrong retirement phase' unless journal.fetch('phase') == 'thread_retiring'
          abort 'tracking disappeared before retirement' unless File.directory?(#{tracking.dump})
        when #{uploads.inspect}
          abort 'upload cleanup preceded tracking preservation' if File.exist?(#{tracking.dump})
        else
          abort 'unexpected confirmation fixture command'
        end
        File.open(#{calls.dump}, 'a') { |file| file.puts JSON.generate(ARGV) }
      RUBY
      fixture_env = {
        'XDG_STATE_HOME' => File.join(workspace, '.xdg-state'),
        DevSession::ENV_PORTAL_COMMAND => [RbConfig.ruby, portal].shelljoin,
        DevSession::ENV_CODEX_SOCKET => socket
      }
      runner = runner_for(workspace, env: fixture_env)
      runner.ensure_tracking_files(slug)
      assert_equal([RbConfig.ruby, portal], runner.instance_variable_get(:@portal_command))
      assert_equal(socket, runner.instance_variable_get(:@codex_socket))
      refute(File.exist?(socket))
      err = StringIO.new

      cli = DevSession::CLI.new(
        ['--workspace', workspace, 'delete', slug, '--as-is'],
        input: TTYInput.new("no\n"),
        out: StringIO.new,
        err:,
        env: fixture_env
      )
      cli.define_singleton_method(:runner) { runner }
      status = cli.run

      assert_equal(1, status, err.string)
      assert_includes(err.string, 'was not confirmed')
      assert(File.directory?(tracking))
      refute(File.exist?(calls))

      err = StringIO.new
      cli = DevSession::CLI.new(
        ['--workspace', workspace, 'delete', slug, '--as-is'],
        input: TTYInput.new("yes\n"),
        out: StringIO.new,
        err:,
        env: fixture_env
      )
      cli.define_singleton_method(:runner) { runner }
      status = cli.run

      assert_equal(0, status, err.string)
      assert_equal([retire, uploads], File.readlines(calls, chomp: true).map { |line| JSON.parse(line) })
      refute(File.exist?(tracking))
      refute(File.exist?(socket))
    end
  end

  def test_remove_discards_an_archived_session
    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      FileUtils.mkdir_p(File.join(workspace, 'archive'))
      File.rename(File.join(workspace, 'work', slug), File.join(workspace, 'archive', slug))

      runner.delete(slug, as_is: true, force: false)

      refute(File.exist?(File.join(workspace, 'archive', slug)))
      assert(File.directory?(File.join(removal_recovery(workspace, slug), 'archive')))
    end
  end

  def test_remove_preserves_the_creation_journal
    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      goal = File.join(workspace, 'goal.txt')
      File.write(goal, "Fix the session.\n")
      runner = runner_for(workspace)
      runner.send(
        :prepare_creation_journal,
        slug,
        goal,
        exclusive: true,
        run_codex: true,
        model: nil,
        effort: nil
      )
      runner.ensure_tracking_files(slug)

      runner.delete(slug, as_is: true, force: false)

      recovery = removal_recovery(workspace, slug)
      assert(File.file?(File.join(recovery, 'creation.json')))
      refute(File.exist?(File.join(workspace, 'worktrees', '.locks', "#{slug}.creation.json")))
    end
  end

  def test_remove_force_refuses_unmanaged_worktree_entries
    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      File.write(File.join(workspace, 'worktrees', slug, 'unmanaged.txt'), "keep me\n")

      error = assert_raises(DevSession::Error) do
        runner.delete(slug, as_is: true, force: true)
      end

      assert_includes(error.message, 'contains unmanaged entries')
      assert_equal(
        "keep me\n",
        File.read(File.join(workspace, 'worktrees', slug, 'unmanaged.txt'))
      )
      assert(File.file?(runner.send(:lifecycle_journal_file, slug, 'delete')), 'accepted removal owner must survive refusal')
    end
  end

  def test_remove_force_refuses_a_symlinked_worktree_entry
    with_workspace do |workspace|
      slug = '2026-06-06-symlinked-worktree'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      outside = File.join(workspace, 'outside-worktree')
      FileUtils.mkdir_p(outside)
      FileUtils.ln_s(outside, File.join(workspace, 'worktrees', slug, 'linked'))

      error = assert_raises(DevSession::Error) do
        runner.delete(slug, as_is: true, force: true)
      end

      assert_includes(error.message, 'contains unmanaged entries')
      assert(File.symlink?(File.join(workspace, 'worktrees', slug, 'linked')))
      assert(File.file?(runner.send(:lifecycle_journal_file, slug, 'delete')), 'accepted removal owner must survive refusal')
    end
  end

  def test_remove_force_refuses_a_worktree_from_a_foreign_repository
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-foreign-worktree'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      Dir.mktmpdir('external-dev-session-repository') do |external|
        FileUtils.mkdir_p(File.join(external, 'repos'))
        create_bare_repo(external, 'sample')
        bare = File.join(external, 'repos', 'sample.git')
        path = File.join(workspace, 'worktrees', slug, 'sample')
        assert_git_success('git', "--git-dir=#{bare}", 'worktree', 'add', path, 'master')

        error = assert_raises(DevSession::Error) do
          runner.delete(slug, as_is: true, force: true)
        end

        assert_includes(error.message, 'outside the canonical repository root')
        assert(File.directory?(path))
        assert(File.file?(runner.send(:lifecycle_journal_file, slug, 'delete')), 'accepted removal owner must survive refusal')
      end
    end
  end

  def test_remove_releases_both_development_cluster_types
    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      helpers = File.join(workspace, 'helpers')
      log = File.join(workspace, 'cluster.log')
      FileUtils.mkdir_p(helpers)
      %w[alpha-devcluster beta-devcluster].each do |name|
        path = File.join(helpers, name)
        script = <<~'SH'
          #!/bin/sh
          if [ "$1" = cleanup-paths ]; then
            printf '%s\n' '{"schema":1,"paths":[]}'
            exit 0
          fi
          name=${0##*/}
          printf '%s:%s:%s\n' "$DEVCLUSTER_WORKSPACE" "$name" "$*" >> "$CLUSTER_LOG"
        SH
        File.write(path, script)
        File.chmod(0o755, path)
      end
      runner = runner_for(
        workspace,
        env: {'PATH' => helpers, 'CLUSTER_LOG' => log},
        alpha_cluster: File.join(helpers, 'alpha-devcluster'),
        beta_cluster: File.join(helpers, 'beta-devcluster')
      )
      runner.ensure_tracking_files(slug)

      runner.delete(slug, as_is: true, force: false)

      assert_equal(
        [
          "#{workspace}:alpha-devcluster:reset #{slug}",
          "#{workspace}:beta-devcluster:reset #{slug}"
        ],
        File.readlines(log, chomp: true)
      )
    end
  end

  def test_remove_retries_upload_cleanup_before_finalizing_the_journal
    with_workspace do |workspace|
      slug = '2026-06-06-upload-cleanup'
      creator = runner_for(workspace)
      creator.ensure_tracking_files(slug)
      manifest = creator.send(:ensure_portal_manifest, slug)
      manifest['codex'] = {'thread_id' => 'thread-inputs'}
      creator.send(:write_portal_manifest, slug, manifest)
      log = File.join(workspace, 'upload-cleanup.log')
      marker = File.join(workspace, 'upload-cleanup-retry')
      portal = File.join(workspace, 'portal')
      File.write(portal, <<~SH)
        #!/bin/sh
        if [ "$1" = uploads ]; then
          printf '%s\n' "$*" >> #{Shellwords.escape(log)}
          if [ ! -e #{Shellwords.escape(marker)} ]; then
            touch #{Shellwords.escape(marker)}
            exit 19
          fi
        fi
      SH
      File.chmod(0o755, portal)
      runner = DevSession::Runner.new(
        workspace:, tmux: NullTmux.new, portal_command: [portal],
        codex_socket: '/run/test/codex.sock', out: StringIO.new, err: StringIO.new,
        today: TODAY, env: {'XDG_STATE_HOME' => File.join(workspace, '.xdg-state')}
      )
      assert_raises(DevSession::CommandError) { runner.delete(slug, as_is: true, force: true) }
      journal_path = runner.send(:lifecycle_journal_file, slug, 'delete')
      assert_equal('tracking_committed', JSON.parse(File.read(journal_path)).fetch('phase'))
      refute(File.exist?(File.join(workspace, 'work', slug)))
      runner.delete(slug, as_is: true, force: true)
      refute(File.exist?(journal_path))
      calls = File.readlines(log, chomp: true)
      assert_equal(2, calls.length)
      assert_equal(calls.first, calls.last)
      assert_includes(calls.first, "--thread-id thread-inputs")
      assert_includes(calls.first, "--session-slug #{slug}")
    end
  end

  def test_remove_retains_recovery_without_touching_worktrees_when_thread_retirement_fails
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      slug = '2026-06-06-demo'
      portal = File.join(workspace, 'portal')
      File.write(portal, "#!/bin/sh\n[ \"$1\" = agent-teams ] && [ \"$2\" = require-unmanaged ] && exit 0\nexit 19\n")
      File.chmod(0o755, portal)
      runner = DevSession::Runner.new(
        workspace:,
        tmux: NullTmux.new,
        portal_command: [portal],
        codex_socket: '/run/test/codex.sock',
        out: StringIO.new,
        err: StringIO.new,
        today: TODAY,
        env: {'XDG_STATE_HOME' => File.join(workspace, '.xdg-state')}
      )
      runner.worktree_add(
        'demo',
        'sample',
        as_is: false,
        name: nil,
        branch: nil,
        base: 'master',
        fetch: false
      )
      manifest_path = File.join(workspace, 'work', slug, 'portal.yml')
      manifest = YAML.safe_load(File.read(manifest_path))
      manifest['codex'] = {
        'thread_id' => 'thread-1',
        'socket_path' => '/run/test/codex.sock',
        'client_version' => '0.153.4'
      }
      File.write(manifest_path, YAML.dump(manifest))

      assert_raises(DevSession::CommandError) do
        runner.delete(slug, as_is: true, force: true)
      end

      assert(File.directory?(File.join(workspace, 'worktrees', slug, 'sample')))
      assert(File.directory?(File.join(workspace, 'work', slug)))
      recovery = removal_recovery(workspace, slug)
      journal = JSON.parse(File.read(runner.send(:lifecycle_journal_file, slug, 'delete')))
      assert_equal('thread_retiring', journal.fetch('phase'))
      assert(File.file?(File.join(recovery, 'recovery.json')))
    end
  end

  def test_remove_seals_the_head_written_by_an_active_turn_before_cleanup
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      slug = '2026-06-06-active-turn-head'
      creator = runner_for(workspace)
      creator.worktree_add(
        slug, 'sample', as_is: true, name: nil, branch: nil,
        base: 'master', fetch: false
      )
      worktree = File.join(workspace, 'worktrees', slug, 'sample')
      portal = File.join(workspace, 'portal.rb')
      File.write(portal, <<~RUBY)
        exit 0 if ARGV[0, 2] == ['agent-teams', 'require-unmanaged']
        exit 0 if ARGV[0, 2] == ['uploads', 'remove-session']
        File.write(File.join(#{worktree.dump}, 'from-active-turn'), "changed\n")
        system(
          {'GIT_AUTHOR_NAME' => 'Test', 'GIT_AUTHOR_EMAIL' => 'test@example.invalid',
           'GIT_COMMITTER_NAME' => 'Test', 'GIT_COMMITTER_EMAIL' => 'test@example.invalid'},
          'git', '-C', #{worktree.dump}, 'add', 'from-active-turn'
        ) or abort 'unable to stage active-turn change'
        system(
          {'GIT_AUTHOR_NAME' => 'Test', 'GIT_AUTHOR_EMAIL' => 'test@example.invalid',
           'GIT_COMMITTER_NAME' => 'Test', 'GIT_COMMITTER_EMAIL' => 'test@example.invalid'},
          'git', '-C', #{worktree.dump}, 'commit', '-m', 'active turn change'
        ) or abort 'unable to commit active-turn change'
      RUBY
      manifest_path = File.join(workspace, 'work', slug, 'portal.yml')
      manifest = YAML.safe_load(File.read(manifest_path))
      manifest['codex'] = {
        'thread_id' => 'thread-1', 'socket_path' => '/run/test/codex.sock',
        'client_version' => '0.153.4'
      }
      File.write(manifest_path, YAML.dump(manifest))
      runner = DevSession::Runner.new(
        workspace:, tmux: NullTmux.new,
        portal_command: [RbConfig.ruby, portal],
        codex_socket: '/run/test/codex.sock',
        out: StringIO.new, err: StringIO.new, today: TODAY,
        env: {'XDG_STATE_HOME' => File.join(workspace, '.xdg-state')}
      )

      runner.delete(slug, as_is: true, force: true)

      recovery = JSON.parse(File.read(File.join(removal_recovery(workspace, slug), 'recovery.json')))
      recorded = recovery.fetch('worktrees').fetch(0)
      assert_equal(
        git_capture_success(
          'git', "--git-dir=#{File.join(workspace, 'repos', 'sample.git')}",
          'rev-parse', slug
        ).strip,
        recorded.fetch('head_sha')
      )
      assert_equal(false, recorded.fetch('dirty'))
      assert_equal(true, recorded.fetch('removed'))
    end
  end

  def test_remove_retry_refuses_a_worktree_added_after_deletion_started
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      create_bare_repo(workspace, 'other')
      slug = '2026-06-06-added-worktree'
      creator = runner_for(workspace)
      creator.worktree_add(
        slug, 'sample', as_is: true, name: nil, branch: nil,
        base: 'master', fetch: false
      )
      portal = File.join(workspace, 'portal')
      File.write(portal, "#!/bin/sh\n[ \"$1\" = agent-teams ] && [ \"$2\" = require-unmanaged ] && exit 0\nexit 19\n")
      File.chmod(0o755, portal)
      manifest_path = File.join(workspace, 'work', slug, 'portal.yml')
      manifest = YAML.safe_load(File.read(manifest_path))
      manifest['codex'] = {
        'thread_id' => 'thread-1', 'socket_path' => '/run/test/codex.sock',
        'client_version' => '0.153.4'
      }
      File.write(manifest_path, YAML.dump(manifest))
      runner = DevSession::Runner.new(
        workspace:, tmux: NullTmux.new, portal_command: [portal],
        codex_socket: '/run/test/codex.sock',
        out: StringIO.new, err: StringIO.new, today: TODAY,
        env: {'XDG_STATE_HOME' => File.join(workspace, '.xdg-state')}
      )
      assert_raises(DevSession::CommandError) do
        runner.delete(slug, as_is: true, force: true)
      end
      added = File.join(workspace, 'worktrees', slug, 'other')
      assert_git_success(
        'git', "--git-dir=#{File.join(workspace, 'repos', 'other.git')}",
        'worktree', 'add', '-b', slug, added, 'master'
      )
      File.write(portal, "#!/bin/sh\nexit 0\n")

      error = assert_raises(DevSession::Error) do
        runner.delete(slug, as_is: true, force: true)
      end

      assert_includes(error.message, 'worktrees were added after deletion started')
      assert(File.directory?(added))
      assert(File.directory?(File.join(workspace, 'worktrees', slug, 'sample')))
    end
  end

  def test_remove_retry_refuses_head_drift_after_inventory_is_sealed
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      slug = '2026-06-06-sealed-head-drift'
      creator = runner_for(workspace)
      creator.worktree_add(
        slug, 'sample', as_is: true, name: nil, branch: nil,
        base: 'master', fetch: false
      )
      helper = File.join(workspace, 'alpha-devcluster')
      marker = File.join(workspace, 'cluster-retried')
      File.write(helper, <<~SH)
        #!/bin/sh
        if [ "$1" = cleanup-paths ]; then
          printf '%s\n' '{"schema":1,"paths":[]}'
          exit 0
        fi
        if [ ! -e #{Shellwords.escape(marker)} ]; then
          : > #{Shellwords.escape(marker)}
          exit 19
        fi
      SH
      File.chmod(0o755, helper)
      runner = DevSession::Runner.new(
        workspace:, tmux: NullTmux.new, cluster_providers: { 'alpha' => helper },
        out: StringIO.new, err: StringIO.new, today: TODAY,
        env: {'XDG_STATE_HOME' => File.join(workspace, '.xdg-state')}
      )
      assert_raises(DevSession::CommandError) do
        runner.delete(slug, as_is: true, force: true)
      end
      worktree = File.join(workspace, 'worktrees', slug, 'sample')
      File.write(File.join(worktree, 'later'), "changed\n")
      assert_git_success('git', '-C', worktree, 'add', 'later')
      assert_git_success(
        'git', '-C', worktree,
        '-c', 'user.name=Test', '-c', 'user.email=test@example.invalid',
        'commit', '-m', 'later change'
      )

      error = assert_raises(DevSession::Error) do
        runner.delete(slug, as_is: true, force: true)
      end

      assert_includes(error.message, 'worktree head sha changed during deletion')
      assert(File.directory?(worktree))
    end
  end

  def test_remove_retry_proves_a_worktree_removed_before_its_journal_update
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      create_bare_repo(workspace, 'other')
      slug = '2026-06-06-partial-worktree-removal'
      runner = runner_for(workspace)
      %w[sample other].each do |project|
        runner.worktree_add(
          slug, project, as_is: true, name: nil, branch: nil,
          base: 'master', fetch: false
        )
      end
      remove = runner.method(:remove_worktree_path)
      interrupted = false
      runner.define_singleton_method(:remove_worktree_path) do |*arguments, **options|
        remove.call(*arguments, **options)
        unless interrupted
          interrupted = true
          raise DevSession::Error, 'simulated interruption after worktree removal'
        end
      end

      assert_raises(DevSession::Error) do
        runner.delete(slug, as_is: true, force: false)
      end
      journal = JSON.parse(File.read(runner.send(:lifecycle_journal_file, slug, 'delete')))
      assert_equal(0, journal.fetch('worktrees').count { |entry| entry.fetch('removed', false) })

      runner.delete(slug, as_is: true, force: false)

      recovery = JSON.parse(File.read(File.join(removal_recovery(workspace, slug), 'recovery.json')))
      assert(recovery.fetch('worktrees').all? { |entry| entry.fetch('removed') })
      refute(File.exist?(File.join(workspace, 'worktrees', slug)))
    end
  end

  def test_remove_rechecks_the_head_immediately_before_worktree_removal
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      slug = '2026-06-06-worktree-removal-race'
      runner = runner_for(workspace)
      runner.worktree_add(
        slug, 'sample', as_is: true, name: nil, branch: nil,
        base: 'master', fetch: false
      )
      worktree = File.join(workspace, 'worktrees', slug, 'sample')
      remove = runner.method(:remove_worktree_path)
      changed = false
      runner.define_singleton_method(:remove_worktree_path) do |*arguments, **options|
        unless changed
          changed = true
          File.write(File.join(worktree, 'raced'), "changed\n")
          system('git', '-C', worktree, 'add', 'raced') or raise 'unable to stage race'
          system(
            'git', '-C', worktree,
            '-c', 'user.name=Test', '-c', 'user.email=test@example.invalid',
            'commit', '-m', 'raced change'
          ) or raise 'unable to commit race'
        end
        remove.call(*arguments, **options)
      end

      error = assert_raises(DevSession::Error) do
        runner.delete(slug, as_is: true, force: true)
      end

      assert_includes(error.message, 'worktree head sha changed during cleanup')
      assert(File.directory?(worktree))
    end
  end

end
