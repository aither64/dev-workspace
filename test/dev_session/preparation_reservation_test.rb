# frozen_string_literal: true

require_relative '../support/dev_session_test_case'

class DevSessionTest < Minitest::Test
  def test_preparation_reservation_refuses_unrelated_start_and_fork_before_effects
    with_workspace do |workspace|
      runner = runner_for(workspace)
      slug = '2026-10-03-reserved-session-work'
      preparation_reservation_fixture(runner, workspace, slug)

      error = assert_raises(DevSession::Error) do
        runner.start(slug, as_is: true, new: false, attach: false, run_codex: false)
      end
      assert_match(/reserved by an accepted portal request/, error.message)
      refute_path_exists(File.join(workspace, 'work', slug))

      error = assert_raises(DevSession::Error) do
        runner.fork('missing-source', slug, as_is: true, json: true)
      end
      assert_match(/reserved by an accepted portal request/, error.message)
      refute_path_exists(File.join(workspace, 'work', slug))

      # A real accepted owner may pass the destination guard, but it still
      # receives the original missing-source refusal without creation effects.
      evidence_directory = File.join(workspace, '.portal-evidence')
      FileUtils.mkdir_p(evidence_directory, mode: 0o700)
      error = assert_raises(DevSession::Error) do
        runner.fork('missing-source', slug, as_is: true, json: true,
                    creation_receipt_id: 'a' * 64, creation_evidence: File.join(evidence_directory, 'complete.json'),
                    expected_source: '2026-10-03-source', expected_source_thread: 'source-thread', expected_source_identity: 'e' * 64)
      end
      assert_equal('no slug found for "missing-source"', error.message)
      refute_path_exists(File.join(workspace, 'work', slug))
      refute_path_exists(runner.send(:fork_journal_file, slug))

      destination = '2026-10-03-clear-destination'
      error = assert_raises(DevSession::Error) do
        runner.fork('missing-source', destination, as_is: true, json: true)
      end
      assert_equal('no slug found for "missing-source"', error.message)
      refute_path_exists(File.join(workspace, 'work', destination))
      refute_path_exists(runner.send(:fork_journal_file, destination))

      error = assert_raises(DevSession::Error) do
        runner.fork('missing-source', destination, as_is: true, json: true,
                    creation_receipt_id: 'invalid', creation_evidence: File.join(evidence_directory, 'complete.json'))
      end
      assert_includes(error.message, 'creation receipt requires a valid ID')
    end
  end

  def test_preparation_reservation_allows_only_exact_receipt_owner
    with_workspace do |workspace|
      runner = runner_for(workspace)
      slug = '2026-10-03-reserved-session-work'
      record, = preparation_reservation_fixture(runner, workspace, slug)
      runner.send(:with_creation_lock, slug) do
        runner.send(:with_slug_lock, slug) do
          error = assert_raises(DevSession::Error) do
            runner.send(:guard_portal_preparation_reservation!, slug, { 'receipt_id' => 'b' * 64 })
          end
          assert_match(/reserved by an accepted portal request/, error.message)
          runner.send(:guard_portal_preparation_reservation!, slug, { 'receipt_id' => record.fetch('receiptId') })
        end
      end
    end
  end

  def test_preparation_reservation_allows_an_unreserved_start_among_supported_versions
    with_workspace do |workspace|
      reserved = '2026-10-03-reserved-pi'
      destination = '2026-10-03-clear-destination'
      out = StringIO.new
      runner = runner_for(workspace, tmux: ManagedTmux.new(destination, workspace:), out:)
      runner.ensure_tracking_files(destination)
      runner.send(:ensure_portal_manifest, destination, tracking_only: true)
      record, = preparation_reservation_fixture(runner, workspace, reserved, version: 3, state: 'handed_off')
      preparation_reservation_fixture(runner, workspace, '2026-10-03-reserved-codex', request_number: 2, receipt_id: 'b' * 64, state: 'handed_off')
      preparation_reservation_fixture(runner, workspace, '2026-10-03-retained-pi', version: 2, request_number: 3, receipt_id: 'c' * 64, state: 'handed_off')

      runner.start(destination, as_is: true, new: false, attach: false, run_codex: false)
      assert_includes(out.string, "session: #{destination}\n")

      error = assert_raises(DevSession::Error) do
        runner.start(reserved, as_is: true, new: false, attach: false, run_codex: false)
      end
      assert_match(/reserved by an accepted portal request/, error.message)
      refute_path_exists(File.join(workspace, 'work', reserved))

      runner.send(:with_creation_lock, reserved) do
        runner.send(:with_slug_lock, reserved) do
          error = assert_raises(DevSession::Error) do
            runner.send(:guard_portal_preparation_reservation!, reserved, { 'receipt_id' => 'b' * 64 })
          end
          assert_match(/reserved by an accepted portal request/, error.message)
          runner.send(:guard_portal_preparation_reservation!, reserved, { 'receipt_id' => record.fetch('receiptId') })
        end
      end
    end
  end

  def test_preparation_reservation_rejects_invalid_versions_before_filtering_by_slug
    with_workspace do |workspace|
      runner = runner_for(workspace)
      record, pending = preparation_reservation_fixture(runner, workspace, '2026-10-03-foreign-preparation')
      path = File.join(pending, "#{record.fetch('requestId')}.json")
      destination = '2026-10-03-clear-destination'
      [[3, 2], [4, 4], [3, '3'], [nil, 3], [1.0, 1], [1, 1.0], [3.0, 3.0]].each do |schema, input_version|
        File.write(path, JSON.generate(record.merge('schema' => schema, 'inputVersion' => input_version)))
        error = assert_raises(DevSession::Error) do
          runner.start(destination, as_is: true, new: false, attach: false, run_codex: false)
        end
        assert_equal('invalid portal session preparation identity', error.message)
        refute_path_exists(File.join(workspace, 'work', destination))
      end
    end
  end

  def test_managed_new_reservation_fences_its_slug_and_allows_unrelated_start
    with_workspace do |workspace|
      slug = '2026-10-03-managed'
      destination = '2026-10-03-clear-destination'
      out = StringIO.new
      runner = runner_for(workspace, tmux: ManagedTmux.new(destination, workspace:), out:)
      runner.ensure_tracking_files(destination)
      runner.send(:ensure_portal_manifest, destination, tracking_only: true)
      record, pending = preparation_reservation_fixture(runner, workspace, slug, version: 4)
      record.delete('handoff')
      record.merge!(
        'phase' => 'reserving', 'base' => 'managed', 'namingOutcome' => 'custom', 'attempt' => 1,
        'snapshotDigest' => 'a' * 64, 'startedAt' => '2026-10-03T00:00:00Z', 'updatedAt' => '2026-10-03T00:00:00Z',
        'snapshot' => { 'goal' => 'text', 'input' => { 'backend' => 'snajpagent', 'attachments' => [], 'uploadScope' => '',
          'date' => '2026-10-03', 'customName' => 'managed', 'provider' => 'fixture-gateway', 'rawPrompt' => 'text',
          'team' => { 'present' => false, 'value' => '' }, 'catalog' => { 'present' => false, 'value' => '' },
          'model' => { 'present' => true, 'value' => 'fixture' }, 'effort' => { 'present' => true, 'value' => 'low' } } },
        'managed' => { 'hostStateRoot' => '/fixture/state', 'package' => '/fixture/app', 'profile' => 'codex-lb',
          'workspaceName' => 'example', 'operationId' => '9' * 32,
          'identity' => { 'backendContract' => 1, 'configDigest' => 'e' * 64, 'sessionIncarnation' => 'a' * 64, 'leadIncarnation' => 'b' * 64,
            'hostInstanceId' => '11111111-1111-4111-8111-111111111111', 'hostRequestId' => '22222222-2222-4222-8222-222222222222',
            'workerRequestId' => '33333333-3333-4333-8333-333333333333' } }
      )
      path = File.join(pending, "#{record.fetch('requestId')}.json")
      File.write(path, JSON.generate(record))
      runner.start(destination, as_is: true, new: false, attach: false, run_codex: false)
      assert_includes(out.string, "session: #{destination}\n")
      error = assert_raises(DevSession::Error) do
        runner.send(:guard_portal_preparation_reservation!, slug, { 'receipt_id' => record.fetch('receiptId') })
      end
      assert_match(/reserved by an accepted managed portal request/, error.message)
      refute_path_exists(File.join(workspace, 'work', slug))

      identity = record.fetch('managed').fetch('identity')
      snapshot = record.fetch('snapshot')
      input = snapshot.fetch('input')
      identity['goalPolicyV1'] = true
      input['automaticGoals'] = true
      input['attachments'] = ['55555555-5555-4555-8555-555555555555']
      input['uploadScope'] = '66666666-6666-4666-8666-666666666666'
      snapshot['privateInputSha256'] = 'b' * 64
      File.write(path, JSON.generate(record))
      runner.send(:guard_portal_preparation_reservation!, destination, nil)
      error = assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, slug, nil) }
      assert_match(/reserved by an accepted managed portal request/, error.message)

      identity.delete('goalPolicyV1')
      File.write(path, JSON.generate(record))
      error = assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, destination, nil) }
      assert_equal('invalid portal session preparation identity', error.message)
      identity['goalPolicyV1'] = true
      snapshot.delete('privateInputSha256')
      File.write(path, JSON.generate(record))
      error = assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, destination, nil) }
      assert_equal('invalid portal session preparation identity', error.message)
      snapshot['privateInputSha256'] = 'b' * 64
      File.write(path, JSON.generate(record.merge('phase' => 'unknown')))
      error = assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, destination, nil) }
      assert_equal('invalid portal session preparation identity', error.message)

      record.merge!('schema' => 5, 'inputVersion' => 5)
      identity['ircControlVersion'] = 2
      preset = {'id' => 'delegated', 'catalogDigest' => 'a' * 64, 'teamDigest' => 'b' * 64,
        'leadModel' => 'fixture', 'leadEffort' => 'low', 'members' => [{'address' => 'reviewer0'}]}
      snapshot['managedTeam'] = {'preset' => preset, 'addIds' => ['11111111-1111-4111-8111-111111111111'],
        'leadContextSha256' => 'c' * 64}
      input['team'] = {'present' => true, 'value' => preset.fetch('id')}
      input['catalog'] = {'present' => true, 'value' => preset.fetch('catalogDigest')}
      identity['nativeTeamFallback'] = true
      File.write(path, JSON.generate(record))
      runner.send(:guard_portal_preparation_reservation!, destination, nil)
      error = assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, slug, nil) }
      assert_match(/reserved by an accepted managed portal request/, error.message)

      [false, nil, 'true'].each do |invalid|
        identity['nativeTeamFallback'] = invalid
        File.write(path, JSON.generate(record))
        error = assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, destination, nil) }
        assert_equal('invalid portal session preparation identity', error.message)
      end
      identity['nativeTeamFallback'] = true
      identity['originalEffortFallback'] = true
      runner.send(:require_managed_new_reservation!, record)
      identity.delete('nativeTeamFallback')
      assert_raises(DevSession::Error) { runner.send(:require_managed_new_reservation!, record) }
      identity.delete('originalEffortFallback')
      identity['nativeDirect'] = true
      record['managed']['profile'] = 'codex'
      input['provider'] = 'openai'
      [false, true].each do |daybreak|
        if daybreak
          identity['primaryDaybreak'] = input['daybreak'] = true
        end
        File.write(path, JSON.generate(record))
        runner.send(:guard_portal_preparation_reservation!, destination, nil)
        error = assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, slug, nil) }
        assert_match(/reserved by an accepted managed portal request/, error.message)
      end
      [false, nil, 'true'].each do |invalid|
        identity['primaryDaybreak'] = invalid
        File.write(path, JSON.generate(record))
        error = assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, destination, nil) }
        assert_equal('invalid portal session preparation identity', error.message)
      end
      identity['primaryDaybreak'] = true
      input.delete('daybreak')
      File.write(path, JSON.generate(record))
      error = assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, destination, nil) }
      assert_equal('invalid portal session preparation identity', error.message)

      input['daybreak'] = true
      identity['nativeTeamFallback'] = true
      File.write(path, JSON.generate(record))
      error = assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, destination, nil) }
      assert_equal('invalid portal session preparation identity', error.message)

      identity.delete('nativeTeamFallback')
      identity['daybreakPreset'] = input['daybreakPreset'] = 'roles1_sol_next_astra_other'
      runner.send(:require_managed_new_reservation!, record)
      identity['daybreakPreset'] = input['daybreakPreset'] = 'roles1_sol_next_sol_other'
      assert_raises(DevSession::Error) { runner.send(:require_managed_new_reservation!, record) }
      identity['daybreakPreset'] = input['daybreakPreset'] = 'gpt-6-sol'
      runner.send(:require_managed_new_reservation!, record)
      identity['originalEffortFallback'] = true
      assert_raises(DevSession::Error) { runner.send(:require_managed_new_reservation!, record) }
      identity.delete('originalEffortFallback')
      input['daybreakPreset'] = 'gpt-6-luna'
      assert_raises(DevSession::Error) { runner.send(:require_managed_new_reservation!, record) }
      input['daybreakPreset'] = 'gpt-6-sol'
      input['catalog']['value'] = 'c' * 64
      File.write(path, JSON.generate(record))
      error = assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, destination, nil) }
      assert_equal('invalid portal session preparation identity', error.message)
    end
  end

  def test_preparation_reservation_ignores_completed_mappings_but_bounds_unfinished_scan
    with_workspace do |workspace|
      runner = runner_for(workspace)
      slug = '2026-10-03-reserved-session-work'
      record, pending = preparation_reservation_fixture(runner, workspace, slug)
      File.unlink(File.join(pending, "#{record.fetch('requestId')}.json"))
      completed = File.join(File.dirname(pending), 'session-preparation-mappings')
      FileUtils.mkdir_p(completed, mode: 0o700)
      File.write(File.join(completed, 'not-part-of-the-cli-scan'), 'not JSON')
      runner.send(:guard_portal_preparation_reservation!, slug, nil)

      513.times do |number|
        id = format('00000000-0000-4000-8000-%012d', number)
        File.write(File.join(pending, "#{id}.json"), '{}')
      end
      error = assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, slug, nil) }
      assert_match(/too many unfinished/, error.message)
    end
  end

  def test_preparation_reservation_uses_the_existing_cross_process_creation_lock
    with_workspace do |workspace|
      runner = runner_for(workspace)
      slug = '2026-10-03-lock-contention'
      lock_path = runner.send(:session_lock_file, slug, kind: 'creation')
      ready_reader, ready_writer = IO.pipe
      release_reader, release_writer = IO.pipe
      pid = Process.fork do
        ready_reader.close
        release_writer.close
        File.open(lock_path, File::RDWR | File::CREAT, 0o600) do |file|
          file.flock(File::LOCK_EX)
          ready_writer.write('1')
          ready_writer.close
          release_reader.read(1)
        end
        exit! 0
      end
      ready_writer.close
      release_reader.close
      assert_equal('1', ready_reader.read(1))
      error = assert_raises(DevSession::Error) do
        runner.start(slug, as_is: true, new: false, attach: false, run_codex: false)
      end
      assert_match(/another dev-session command/, error.message)
      refute_path_exists(File.join(workspace, 'work', slug))
    ensure
      release_writer&.write('1')
      release_writer&.close
      ready_reader&.close
      Process.wait(pid) if pid
    end
  end

  def test_preparation_reservation_survives_paused_failed_and_handoff_recovery
    with_workspace do |workspace|
      runner = runner_for(workspace)
      slug = '2026-10-03-reserved-session-work'
      record, pending = preparation_reservation_fixture(runner, workspace, slug)
      path = File.join(pending, "#{record.fetch('requestId')}.json")
      %w[paused failed handed_off].each do |state|
        record['state'] = state
        File.write(path, JSON.generate(record))
        assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, slug, nil) }
        runner.send(:guard_portal_preparation_reservation!, slug, { 'receipt_id' => record.fetch('receiptId') })
      end
      record['state'] = 'terminal'
      File.write(path, JSON.generate(record))
      runner.send(:guard_portal_preparation_reservation!, slug, nil)
    end
  end

  def test_preparation_reservation_receipt_handoff_remains_owned_without_full_record
    with_workspace do |workspace|
      runner = runner_for(workspace)
      slug = '2026-10-03-reserved-session-work'
      record, pending = preparation_reservation_fixture(runner, workspace, slug)
      File.unlink(File.join(pending, "#{record.fetch('requestId')}.json"))
      receipts = File.join(File.dirname(pending), 'creations')
      FileUtils.mkdir_p(receipts, mode: 0o700)
      path = File.join(receipts, "#{slug}.json")
      receipt = { 'schema' => 1, 'workspace' => workspace, 'request' => { 'slug' => slug },
                  'receiptId' => record.fetch('receiptId'), 'state' => 'paused' }
      File.write(path, JSON.generate(receipt))
      File.chmod(0o600, path)
      assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, slug, nil) }
      runner.send(:guard_portal_preparation_reservation!, slug, { 'receipt_id' => record.fetch('receiptId') })
      receipt['state'] = 'ready'
      File.write(path, JSON.generate(receipt))
      runner.send(:guard_portal_preparation_reservation!, slug, nil)
    end
  end

  def test_preparation_reservation_rejects_malformed_private_records_before_effects
    with_workspace do |workspace|
      runner = runner_for(workspace)
      slug = '2026-10-03-reserved-session-work'
      record, pending = preparation_reservation_fixture(runner, workspace, slug)
      path = File.join(pending, "#{record.fetch('requestId')}.json")
      [record.merge('workspace' => '/another-workspace'), record.merge('handoff' => 'wrong-shape')].each do |invalid|
        File.write(path, JSON.generate(invalid))
        assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, slug, nil) }
      end
      File.write(path, JSON.generate(record))
      File.chmod(0o644, path)
      assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, slug, nil) }
      File.chmod(0o600, path)
      target = File.join(File.dirname(pending), 'private-record.json')
      File.rename(path, target)
      File.symlink(target, path)
      assert_raises(DevSession::Error) { runner.send(:guard_portal_preparation_reservation!, slug, nil) }
      refute_path_exists(File.join(workspace, 'work', slug))
    end
  end

  private

  def preparation_reservation_fixture(runner, workspace, slug, version: 1, request_number: 1, receipt_id: 'a' * 64, state: 'running')
    workspace_id = "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}"
    root = File.join(runner.instance_variable_get(:@workspace_state_root), 'portal', workspace_id, 'session-preparations')
    FileUtils.mkdir_p(root, mode: 0o700)
    record = {
      'schema' => version, 'workspace' => workspace,
      'requestId' => format('00000000-0000-4000-8000-%012d', request_number),
      'inputVersion' => version, 'inputDigest' => 'c' * 64,
      'receiptId' => receipt_id, 'state' => state,
      'slug' => slug, 'epoch' => 'd' * 64, 'handoff' => { 'slug' => slug }
    }
    path = File.join(root, "#{record.fetch('requestId')}.json")
    File.write(path, JSON.generate(record))
    File.chmod(0o600, path)
    [record, root]
  end
end
