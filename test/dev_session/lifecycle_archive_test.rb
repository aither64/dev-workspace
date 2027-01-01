# frozen_string_literal: true

require 'timeout'
require_relative '../support/dev_session_test_case'

class DevSessionTest < Minitest::Test
  def test_snajpagent_archive_recovers_the_exact_sidecar_without_codex
    assert_snajpagent_archive_recovers_exact_sidecar(resumed: false)
  end

  def test_snajpagent_archive_after_revive_retains_completed_arm_on_exact_retry
    assert_snajpagent_archive_recovers_exact_sidecar(resumed: true)
  end

  def test_snajpagent_fork_archive_retains_state_only_creation_after_revive
    assert_snajpagent_archive_recovers_exact_sidecar(resumed: true, fork: true)
  end

  def test_snajpagent_cohort_archive_recovers_the_exact_sidecar_without_codex
    assert_snajpagent_archive_recovers_exact_sidecar(resumed: false, cohort: true)
  end

  def test_snajpagent_cohort_reseal_keeps_the_completed_resume_on_exact_retry
    assert_snajpagent_archive_recovers_exact_sidecar(resumed: true, cohort: true)
  end

  def test_snajpagent_full_archive_recovers_both_measured_envelope_widths
    # Sampled and drained backend sizes including LF, for 6 through 10 writers.
    first = [[17_333, 26_753], [19_755, 30_630], [22_181, 34_513], [24_607, 38_396], [27_027, 42_270]]
    second = [[59_455, 68_875], [67_850, 78_725], [76_277, 88_609], [84_732, 98_521], [93_209, 108_452]]
    first.zip(second).each_with_index do |(original, revived), index|
      assert_snajpagent_archive_recovers_exact_sidecar(resumed: false, cohort: true, writers: index + 6, widths: original)
      assert_snajpagent_archive_recovers_exact_sidecar(resumed: true, cohort: true, writers: index + 6, widths: revived)
    end
  end

  def test_large_lifecycle_journal_requires_a_managed_archive_cohort
    with_workspace do |workspace|
      runner = runner_for(workspace)
      slug = '2026-06-06-managed-archive'
      operation = 'a' * 64
      path = runner.send(:lifecycle_journal_file, slug, 'archive')
      FileUtils.mkdir_p(File.dirname(path))
      proof = {'fixture_detail' => ''}
      target = {'session' => {'Workspace' => workspace, 'Slug' => slug}}
      backend = {'schema' => 4, 'phase' => 'sampled', 'operation_id' => operation,
                 'cohort' => {'members' => [{'sampled' => {}}]}, 'sample' => {'journal' => proof, 'target' => target},
                 'prepare' => {'Generation' => 0}}
      heads = (1..1500).to_h { |index| ["repo#{index}", '1' * 40] }
      record = {'schema' => 6, 'slug' => slug, 'workspace' => workspace, 'operation_id' => operation,
                'phase' => 'prepared', 'mode' => 'archived', 'proven_heads' => heads,
                'finalized_at' => '2026-12-18T12:00:00Z', 'retained_thread_id' => nil,
                'target_tracking_sha256' => 'b' * 64, 'snajpagent' => backend}
      maximum = DevSession::ArchiveCleanup::MAX_BYTES
      proof['fixture_detail'] = 'x' * (maximum - JSON.generate(record).bytesize - 1)
      File.write(path, JSON.generate(record) + "\n", perm: 0600)
      assert_equal(maximum, File.size(path))
      assert_equal(record, runner.send(:load_archive_journal, slug, operation_id: operation))
      assert_raises(DevSession::Error) { runner.send(:load_archive_journal, slug, operation_id: 'c' * 64) }
      assert_raises(DevSession::Error) { runner.send(:load_lifecycle_journal, path, slug) }
      File.open(path, 'a') { |file| file.write(' ') }
      assert_raises(DevSession::Error) { runner.send(:load_archive_journal, slug) }
      proof['fixture_detail'] = 'x' * DevSession::AUTHORITY_MAX_SIZE
      [nil, {'members' => []}, {'members' => [true]}].each do |cohort|
        backend['cohort'] = cohort
        File.write(path, JSON.generate(record) + "\n")
        assert_raises(DevSession::Error) { runner.send(:load_archive_journal, slug) }
      end
      backend['cohort'] = {'members' => [{'sampled' => {}}]}
      target['session']['Slug'] = 'other'
      File.write(path, JSON.generate(record) + "\n")
      assert_raises(DevSession::Error) { runner.send(:load_archive_journal, slug) }

      target['session']['Slug'] = slug
      backend['schema'] = 5
      backend['cohort']['members'] << {'sampled' => {}}
      backend['completed_resume'] = {
        'request' => {'operation_id' => 'd' * 64, 'spec' => {}, 'cohort' => {'members' => [{}]}},
        'phase' => 'ready', 'host' => {}, 'owner' => nil, 'running' => {}, 'supervisor' => nil,
        'worker' => nil, 'members' => [{}]
      }
      File.write(path, JSON.generate(record) + "\n")
      assert_equal(record, runner.send(:load_archive_journal, slug))
      backend['cohort']['room_irc'] = {'generation' => 'e' * 32}
      File.write(path, JSON.generate(record) + "\n")
      assert_raises(DevSession::Error) { runner.send(:load_archive_journal, slug) }
      backend['completed_resume']['members'][0] = {'worker' => {'member' => 'implementer1'}}
      backend['cohort']['members'][0]['worker'] = {'worker' => {'member' => 'implementer1'}}
      File.write(path, JSON.generate(record) + "\n")
      assert_equal(record, runner.send(:load_archive_journal, slug))
      backend['cohort']['members'].reverse!
      File.write(path, JSON.generate(record) + "\n")
      assert_raises(DevSession::Error) { runner.send(:load_archive_journal, slug) }
    end
  end

  def test_sensitive_snajpagent_solo_archive_marks_moved_tracking
    assert_snajpagent_archive_recovers_exact_sidecar(resumed: false, sensitive: true)
  end

  def test_sensitive_snajpagent_full_archive_marks_moved_tracking
    assert_snajpagent_archive_recovers_exact_sidecar(resumed: false, cohort: true, sensitive: true)
  end

  def test_sensitive_snajpagent_solo_retries_the_moved_tracking
    assert_snajpagent_archive_recovers_exact_sidecar(resumed: false, sensitive: true, interrupted_move: :moved)
  end

  def test_sensitive_snajpagent_full_retries_the_moved_tracking
    assert_snajpagent_archive_recovers_exact_sidecar(resumed: false, cohort: true, sensitive: true, interrupted_move: :tracking_archived)
  end

  def assert_snajpagent_archive_recovers_exact_sidecar(resumed:, fork: false, cohort: false, sensitive: false, interrupted_move: false,
                                                      writers: nil, widths: nil)
    with_workspace do |workspace|
      slug, operation = '2026-06-06-managed-archive', 'a' * 64
      state = File.join(workspace, '.xdg-state', 'dev-workspaces')
      authority = File.join(workspace, 'authority')
      package = File.join(workspace, 'package')
      profile = File.join(workspace, 'profile')
      runner = runner_for(workspace, authority_dir: authority, env: {
                            'DEV_WORKSPACE_NAME' => 'fixture', 'DEV_WORKSPACES_CONFIG' => File.join(workspace, 'registry'),
                            'DEV_WORKSPACE_DEFER_TRACKING' => '1'
                          })
      if sensitive
        assert_git_success('git', 'init', '-b', 'master', workspace)
        configure_git_identity(workspace)
        File.write(File.join(workspace, '.gitignore'), ".xdg-state/\nworktrees/\n")
        assert_git_success('git', '-C', workspace, 'add', '.gitignore')
        assert_git_success('git', '-C', workspace, 'commit', '-m', 'workspace fixture')
        runner.send(:select_sensitivity!, slug, requested: true)
        starting_head = git_capture_success('git', '-C', workspace, 'rev-parse', 'HEAD')
      end
      runner.ensure_tracking_files(slug)
      original = File.join(workspace, 'work', slug)
      manifest = {
        'schema' => 8, 'slug' => slug, 'backend' => {'kind' => 'snajpagent', 'contract' => 1, 'session_incarnation' => 'b' * 64},
        'repositories' => [], 'creation' => {'state' => 'ready', 'goal_sha256' => 'c' * 64, 'initial_goal_sent' => true}
      }
      if fork
        manifest['creation'] = {'state' => 'ready'}
        manifest['forked_from'] = '2026-06-05-fork-parent'
      end
      manifest['sensitive'] = true if sensitive
      File.write(File.join(original, 'portal.yml'), YAML.dump(manifest))
      commit_terminal_tracking_only(workspace, slug, lifecycle: 'active') unless sensitive
      sensitivity_path = runner.send(:sensitivity_file, slug)
      admission_hold = File.join(workspace, 'archive-admission-held')
      change_tracking_during_proof = File.join(workspace, 'archive-change-tracking-during-proof')
      archived_plan = File.join(workspace, 'archive', slug, 'plan.md')
      tracking_parents = [File.join(workspace, 'work'), File.join(workspace, 'archive')]
      parent_sync_hold = false
      parent_syncs_at_marker = nil
      successful_parent_syncs = []
      if interrupted_move == :moved
        runner.define_singleton_method(:fsync_directory) do |path|
          if tracking_parents.include?(path) && !File.exist?(original)
            unless @fixture_move_interrupted
              @fixture_move_interrupted = true
              raise DevSession::Error, 'fixture interrupted before the privacy marker save'
            end
            raise DevSession::Error, 'fixture tracking parent sync failed' if parent_sync_hold

            super(path)
            successful_parent_syncs << path
          else
            super(path)
          end
        end
        runner.define_singleton_method(:write_sensitivity_record!) do |target, marker|
          parent_syncs_at_marker = successful_parent_syncs.dup if marker['archived']
          super(target, marker)
        end
      elsif interrupted_move == :tracking_archived
        runner.define_singleton_method(:advance_archive!) do |target, journal, phase|
          super(target, journal, phase)
          if phase == 'tracking_archived' && !@fixture_move_interrupted
            @fixture_move_interrupted = true
            raise DevSession::Error, 'fixture interrupted before the privacy marker save'
          end
        end
      end
      binding_dir = WorkspaceSessionBackends.binding_directory(state, workspace)
      FileUtils.mkdir_p(binding_dir, mode: 0700)
      binding = {
        'schema' => 1, 'workspace' => workspace, 'slug' => slug, 'backend' => 'snajpagent', 'backend_contract' => 1,
        'session_incarnation' => 'b' * 64, 'creation_receipt_id' => 'd' * 64, 'revision' => 3, 'state' => 'ready',
        'conversations' => [{'address' => 'lead', 'incarnation' => 'e' * 64, 'native_id' => '1' * 32, 'state' => 'ready'}]
      }
      binding_path = File.join(binding_dir, slug + '.json')
      roster = runner.send(:direct_team_state_path, slug)
      if cohort
        peer_count = writers ? writers - 1 : (sensitive ? 5 : 1)
        binding['revision'] = 3 + 2 * peer_count
        peer_count.times do |index|
          binding['conversations'] << {'address' => "implementer#{index}", 'incarnation' => format('%064x', index + 3),
                                       'native_id' => format('%032x', index + 2), 'state' => 'ready'}
        end
        FileUtils.mkdir_p(File.dirname(roster), mode: 0700)
        # The installed helper owns the roster proof. The Ruby writer only
        # uses presence when choosing the managed lifecycle route.
        File.write(roster, JSON.generate('schema' => 6, 'revision' => 2 * peer_count), perm: 0600)
      end
      File.write(binding_path, JSON.generate(binding), perm: 0600)
      %i[require_codex_session_backend! require_archive_check! quiesce_explicit_archive! quiesce_and_require_idle!
         ensure_archive_conversations_ready! expire_communication! retire_session_runtime!].each do |method|
        runner.define_singleton_method(method) { |*, **| raise "selected ordinary backend action #{method}" }
      end

      journal_path = runner.send(:lifecycle_journal_file, slug, 'archive')
      sidecar_path = DevSession::ArchiveCleanup.new(runner, slug).path
      recovery = File.join(state, 'archived-worktrees', File.basename(File.dirname(runner.send(:direct_team_state_path, slug))), slug, operation)
      terminal_path = File.join(recovery, 'lifecycle.json')
      runner.define_singleton_method(:archive_cleanup_check_completed!) do |target, journal, recorded_retirement:|
        if recorded_retirement && !@fixture_archive_retirement_interrupted
          @fixture_archive_retirement_interrupted = true
          raise DevSession::Error, 'fixture interrupted after terminal archive publication'
        end
        super(target, journal, recorded_retirement:)
      end
      calls = File.join(workspace, 'archive-helper-calls')
      helper = File.join(package, 'bin', 'workspace-portal')
      FileUtils.mkdir_p(File.dirname(helper))
      sample = {'communication_sha256' => 'f' * 64}
      if sensitive
        sample['receipt_id'] = binding.fetch('creation_receipt_id')
        sample['lead_incarnation'] = binding.fetch('conversations').first.fetch('incarnation')
        sample['target'] = {'session' => {'Workspace' => workspace, 'Slug' => slug, 'Incarnation' => binding.fetch('session_incarnation')},
                            'binding_revision' => binding.fetch('revision')}
      end
      sample.merge!('initial_seq' => 2, 'initial_request_id' => '9' * 32) if fork
      record = {'schema' => resumed ? 5 : 2, 'phase' => 'sampled', 'operation_id' => operation,
                'sample' => sample, 'prepare' => {'Generation' => 0}}
      if cohort
        record['schema'] = 4 unless resumed
        sample['journal'] = {}
        record['cohort'] = {'members' => Array.new(peer_count) { {'sampled' => {}} }}
      end
      if resumed
        sample['journal'] = {}
        sample['owner'] = {'InstanceID' => '1' * 32}
        sample['worker'] = {'worker' => {'request_id' => 'fixture'}, 'host' => {'version' => 1}}
        record['completed_resume'] = {
          'request' => {'operation_id' => 'b' * 64, 'spec' => {},
                        'archive' => {'archive_operation' => 'c' * 64, 'archive_sha256' => 'd' * 64}},
          'phase' => 'lead-proved', 'host' => {}, 'running' => {}, 'supervisor' => sample.dig('worker', 'host'),
          'worker' => sample.dig('worker', 'worker'), 'owner' => sample.fetch('owner')
        }
        if cohort
          record['completed_resume']['phase'] = 'ready'
          record['completed_resume']['request']['cohort'] = {'members' => Array.new(peer_count) { {} }}
          record['completed_resume']['members'] = Array.new(peer_count) { {'worker' => {}, 'ready' => {}} }
        end
      end
      if widths
        record['cohort']['room_irc'] = {'generation' => 'e' * 32}
        sample['target'] = {'session' => {'Workspace' => workspace, 'Slug' => slug}}
        proof = resumed ? record['completed_resume']['request']['spec'] : record['cohort']['members'].last['worker'] = {}
        proof['fixture_context'] = ''
        proof['fixture_context'] = 'x' * (widths.first - JSON.generate(record).bytesize - 1)
        assert_equal(widths.first, JSON.generate(record).bytesize + 1)
      end
      File.write(helper, <<~RUBY, perm: 0700)
        #!#{RbConfig.ruby}
        require 'json'
        verb, action, *remainder = ARGV
        flags = remainder.each_slice(2).to_h
        abort unless verb == 'snajpagent-runtime' && flags.fetch('--operation-id') == #{operation.inspect} &&
          flags.fetch('--slug') == #{slug.inspect} &&
          flags.fetch('--registry') == #{File.join(workspace, 'registry').inspect}
        %w[transition creation runtime].each { |name| IO.for_fd(Integer(flags.fetch('--' + name + '-fd')), autoclose: false).stat }
        File.open(#{calls.inspect}, 'a') { |file| file.puts(action) }
        journal_path, sidecar_path = #{[journal_path, sidecar_path].inspect}
        if action == 'archive-preflight'
          abort if File.exist?(journal_path) || File.exist?(sidecar_path)
          puts #{JSON.generate(record).inspect}
        elsif action == 'archive-continue'
          sidecar = JSON.parse(File.read(sidecar_path))
          if !File.exist?(journal_path)
            abort if #{sensitive} && !JSON.parse(File.read(#{sensitivity_path.inspect}))['archived']
            terminal = JSON.parse(File.read(#{terminal_path.inspect}))
            abort unless sidecar['completed'] && terminal['phase'] == 'archived' && terminal['snajpagent'] == sidecar['snajpagent']
            puts JSON.generate(terminal.fetch('snajpagent'))
            exit
          end
          journal = JSON.parse(File.read(journal_path))
          abort unless journal['schema'] == 6 && sidecar['schema'] == 5 && sidecar['sealed'] && !sidecar.key?('phase')
          record = journal.fetch('snajpagent')
          if #{sensitive} && !File.exist?(#{original.inspect})
            abort 'fixture installed admission held' if File.exist?(#{admission_hold.inspect})
            marker = JSON.parse(File.read(#{sensitivity_path.inspect}))
            pending = %w[clusters_released tracking_archived].include?(journal['phase']) &&
              record['phase'] == 'drained' && record == sidecar['snajpagent'] && !sidecar['completed']
            abort 'fixture Go refuses live privacy marker on moved tracking' unless marker['archived'] || pending
          end
          case record['phase']
          when 'sampled'
            abort unless journal['phase'] == 'prepared'
            copy = sidecar.fetch('snajpagent')
            if copy['phase'] == 'sampled'
              copy['phase'] = 'quiescing'
              File.write(sidecar_path, JSON.generate(sidecar))
              exit 9
            end
            abort unless copy['phase'] == 'quiescing'
            record.update('phase' => 'drained', 'prepare' => {'Generation' => 7}, 'receipt' => {}, 'drained' => record.fetch('sample').fetch('target', {}))
            if (width = #{widths&.last.inspect})
              record['receipt']['fixture_detail'] = ''
              remaining = width - JSON.generate(record).bytesize - 1
              record['receipt']['fixture_detail'] = '"' * (remaining / 2) + 'x' * (remaining % 2)
              abort unless JSON.generate(record).bytesize + 1 == width
            end
            sidecar['snajpagent'] = record
            File.write(sidecar_path, JSON.generate(sidecar))
            File.write(journal_path, JSON.generate(journal))
          when 'drained'
            abort unless record == sidecar['snajpagent']
          else
            abort
          end
          if File.exist?(#{change_tracking_during_proof.inspect})
            File.write(#{archived_plan.inspect}, "# Changed during the stopped proof\n")
          end
          puts JSON.generate(record)
        else
          abort
        end
      RUBY
      File.symlink(package, profile)
      transition_path = File.join(state, 'transition.lock')
      File.open(transition_path, File::RDWR | File::CREAT, 0600) do |file|
        file.flock(File::LOCK_SH)
        invocation = DevSession::CommunicationInvocation.new(file:, path: transition_path, package:, profile:)
        runner.with_communication_invocation(invocation) do
          archive = -> { runner.archive(slug, as_is: true, explicit: true, operation_id: operation) }
          if cohort && !resumed
            incomplete = Marshal.load(Marshal.dump(binding))
            incomplete['revision'] = 4
            incomplete['conversations'].last['state'] = 'creating'
            wrong_revision = binding.merge('revision' => 6)
            [incomplete, wrong_revision].each do |candidate|
              File.write(binding_path, JSON.generate(candidate))
              error = assert_raises(DevSession::Error, &archive)
              assert_equal('invalid managed snajpagent archive evidence', error.message)
            end
            File.write(binding_path, JSON.generate(binding))

            authority_file = runner.send(:authority_file, slug)
            FileUtils.mkdir_p(File.dirname(authority_file), mode: 0700)
            File.write(authority_file, '{}', perm: 0600)
            error = assert_raises(DevSession::Error, &archive)
            assert_equal('invalid managed snajpagent archive evidence', error.message)
            File.unlink(authority_file)

            refute(File.exist?(calls))
            refute(File.exist?(journal_path))
            refute(File.exist?(sidecar_path))
          end
          interruption = assert_raises(DevSession::CommandError, &archive)
          assert_equal(9, interruption.status.exitstatus, interruption.message)
          assert_equal('sampled', JSON.parse(File.read(journal_path)).dig('snajpagent', 'phase'))
          assert_equal('quiescing', JSON.parse(File.read(sidecar_path)).dig('snajpagent', 'phase'))
          assert_equal(manifest, YAML.safe_load_file(File.join(original, 'portal.yml')))

          assert_raises(DevSession::Error) { runner.archive(slug, as_is: true, explicit: true, operation_id: '9' * 64) }
          if interrupted_move
            assert_equal('fixture interrupted before the privacy marker save', assert_raises(DevSession::Error, &archive).message)
            refute(File.exist?(original))
            assert_equal(interrupted_move == :moved ? 'clusters_released' : 'tracking_archived', JSON.parse(File.read(journal_path))['phase'])
            refute(runner.send(:sensitivity_record, slug)['archived'])
            marker_before = File.binread(sensitivity_path)
            if interrupted_move == :moved
              calls_before = File.binread(calls)
              parent_sync_hold = true
              assert_equal('fixture tracking parent sync failed', assert_raises(DevSession::Error, &archive).message)
              assert_equal(calls_before, File.binread(calls))
              assert_equal(marker_before, File.binread(sensitivity_path))
              parent_sync_hold = false
            end
            if cohort
              File.write(admission_hold, '')
              error = assert_raises(DevSession::CommandError, &archive)
              assert_match(/fixture installed admission held/, error.message)
              assert_equal(marker_before, File.binread(sensitivity_path), 'held installed authority rewrote marker')
              File.unlink(admission_hold)
              plan = File.binread(archived_plan)
              File.write(change_tracking_during_proof, '')
              error = assert_raises(DevSession::Error, &archive)
              assert_match(/archived tracking changed during recovery/, error.message)
              assert_equal(marker_before, File.binread(sensitivity_path), 'changed target rewrote marker')
              File.unlink(change_tracking_during_proof)
              File.binwrite(archived_plan, plan)
              archive_dir = File.join(workspace, 'archive', slug)
              assert_sensitive_archive_refuses_changed_recovery(archive, archive_dir, journal_path, sidecar_path, sensitivity_path, binding_path)
            end
          end
          assert_equal('fixture interrupted after terminal archive publication', assert_raises(DevSession::Error, &archive).message)
          refute(File.exist?(journal_path))
          assert(File.exist?(sidecar_path))
          if interrupted_move == :moved
            assert_equal(tracking_parents, parent_syncs_at_marker, 'both tracking parents must sync before the marker')
          end
          marker_inode = File.stat(sensitivity_path).ino if sensitive
          input = StringIO.new("yes\n")
          input.define_singleton_method(:tty?) { true }
          err = StringIO.new
          cli = DevSession::CLI.new(['archive', slug, '--as-is'], input:, out: StringIO.new, err:)
          cli.define_singleton_method(:runner) { runner }
          assert_equal(0, cli.run, err.string)
          refute(File.exist?(journal_path))
          refute(File.exist?(sidecar_path))
          if sensitive
            assert(runner.send(:sensitivity_record, slug)['archived'])
            assert_equal(marker_inode, File.stat(sensitivity_path).ino)
            assert_equal(starting_head, git_capture_success('git', '-C', workspace, 'rev-parse', 'HEAD'))
            assert_empty(git_capture_success('git', '-C', workspace, 'status', '--porcelain', '--',
                                            File.join('archive', slug), File.join('work', slug)))
          end
          result = YAML.safe_load_file(File.join(workspace, 'archive', slug, 'portal.yml'))
          assert_equal([8, operation, manifest['creation']], result.values_at('schema', 'archive_operation_id', 'creation'))
          assert_equal(manifest['forked_from'], result['forked_from']) if fork
          terminal = JSON.parse(File.read(terminal_path)).fetch('snajpagent')
          assert_equal([2, '9' * 32], terminal.fetch('sample').values_at('initial_seq', 'initial_request_id')) if fork
          assert_equal(record['schema'], terminal['schema'])
          if resumed
            assert_equal(record.fetch('completed_resume'), terminal.fetch('completed_resume'))
          else
            refute(terminal.key?('completed_resume'))
          end
          continuations = interrupted_move ? (cohort ? 9 : 6) : 5
          assert_equal(['archive-preflight', *Array.new(continuations, 'archive-continue')],
                       File.readlines(calls, chomp: true))
        end
      end
    end
  end

  def assert_sensitive_archive_refuses_changed_recovery(archive, archive_dir, journal, sidecar, marker, binding)
    original_marker = File.binread(marker)
    journal_bytes = File.binread(journal)
    sidecar_bytes = File.binread(sidecar)
    failed = lambda do
      expected_marker = File.binread(marker) if File.exist?(marker)
      expected_journal = File.binread(journal)
      expected_sidecar = File.binread(sidecar)
      assert_raises(DevSession::Error, &archive)
      if expected_marker
        assert_equal(expected_marker, File.binread(marker))
      else
        refute(File.exist?(marker))
      end
      assert_equal(expected_journal, File.binread(journal))
      assert_equal(expected_sidecar, File.binread(sidecar))
    end

    [
      [journal, JSON.generate(JSON.parse(journal_bytes).merge('phase' => 'tracking_saved'))],
      [sidecar, JSON.generate(JSON.parse(sidecar_bytes).merge('finalized_at' => '2025-01-01T00:00:00Z'))],
      [marker, JSON.generate(JSON.parse(original_marker).merge('slug' => 'foreign'))],
      [marker, JSON.generate(JSON.parse(original_marker).merge('schema' => 1.0))],
      [binding, JSON.generate(JSON.parse(File.read(binding)).merge('session_incarnation' => '7' * 64))],
      [File.join(archive_dir, 'plan.md'), "# Changed archived plan\n"]
    ].each do |path, changed|
      original = File.binread(path)
      File.binwrite(path, changed)
      failed.call
      File.binwrite(path, original)
    end

    moved = archive_dir + '.fixture-original'
    File.rename(archive_dir, moved)
    FileUtils.cp_r(moved, archive_dir, preserve: true)
    failed.call
    File.rename(archive_dir, archive_dir + '.fixture-copy')
    File.rename(moved, archive_dir)

    retained_marker = marker + '.fixture-original'
    File.rename(marker, retained_marker)
    failed.call
    File.symlink(retained_marker, marker)
    failed.call
    assert(File.symlink?(marker))
    File.unlink(marker)
    File.rename(retained_marker, marker)
    assert_equal(original_marker, File.binread(marker))
  end

  def test_stop_rejects_an_archive_without_committed_active_history
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      archive = File.join(workspace, 'archive', slug)
      FileUtils.mkdir_p(archive)
      File.write(File.join(archive, 'plan.md'), "# Plan\n")
      File.write(
        File.join(archive, 'state.md'),
        "---\nlifecycle: complete\n---\n\n# #{slug}\n\n## Status\n"
      )
      assert_git_success('git', 'init', '-b', 'master', workspace)
      configure_git_identity(workspace)
      assert_git_success('git', '-C', workspace, 'add', File.join('archive', slug))
      assert_git_success('git', '-C', workspace, 'commit', '-m', 'terminal archive only')

      tmux = ManagedTmux.new(slug, workspace:)
      error = assert_raises(DevSession::Error) do
        runner_for(workspace, tmux:).stop(slug, as_is: true)
      end

      assert_match(/no committed active lifecycle/, error.message)
      refute(tmux.killed)
    end
  end

  def test_finalize_accepts_abandoned_lifecycle
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      commit_tracking(workspace, slug, lifecycle: 'abandoned')

      finalize_core(runner, 'demo', as_is: false)

      assert(File.directory?(File.join(workspace, 'archive', slug)))
    end
  end

  def test_finalize_refuses_active_lifecycle
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      commit_tracking(workspace, slug, lifecycle: 'active')

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, 'demo', as_is: false)
      end

      assert_match(/lifecycle is not terminal/, error.message)
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

  def test_finalize_refuses_missing_tracking_file
    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      FileUtils.rm(File.join(workspace, 'work', slug, 'plan.md'))

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, 'demo', as_is: false)
      end

      assert_match(/missing tracking files/, error.message)
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

  def test_finalize_refuses_tracking_without_a_prior_commit
    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      set_lifecycle(workspace, slug, 'complete')

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, 'demo', as_is: false)
      end

      assert_match(/tracking files have no prior commit/, error.message)
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

  def test_finalize_refuses_tracking_without_a_committed_active_state
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      commit_terminal_tracking_only(workspace, slug, lifecycle: 'complete')

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, 'demo', as_is: false)
      end

      assert_match(/no committed active lifecycle/, error.message)
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

  def test_finalize_uses_only_front_matter_for_current_lifecycle
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      commit_tracking(workspace, slug, lifecycle: 'active')
      state = File.join(workspace, 'work', slug, 'state.md')
      File.write(
        state,
        state_with_body_lifecycle(File.read(state), 'complete')
      )

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, slug, as_is: true)
      end

      assert_match(/not terminal: active/, error.message)
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

  def test_finalize_refuses_missing_lifecycle_front_matter
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      state = File.join(workspace, 'work', slug, 'state.md')
      content = File.read(state).sub(/\A---\nlifecycle: active\n---\n\n/, '')
      File.write(state, "#{content}\n- Lifecycle: complete\n")

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, slug, as_is: true)
      end

      assert_match(/must start with lifecycle YAML front matter/, error.message)
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

  def test_lifecycle_front_matter_has_exact_boundaries
    with_workspace do |workspace|
      runner = runner_for(workspace)
      assert_nil(
        runner.send(
          :validate_terminal_lifecycle_content!,
          "---\r\nlifecycle: complete\r\n---\r\n\r\n# State\r\n"
        )
      )

      invalid = [
        " \n---\nlifecycle: complete\n---\n",
        "\uFEFF---\nlifecycle: complete\n---\n",
        "---\nlifecycle: complete\nowner: agent\n---\n",
        "---\nlifecycle: complete\n--- trailing\n"
      ]
      invalid.each do |content|
        error = assert_raises(DevSession::Error) do
          runner.send(:validate_terminal_lifecycle_content!, content)
        end
        assert_match(/must start with lifecycle YAML front matter/, error.message)
      end
    end
  end

  def test_ruby_lifecycle_parser_accepts_shared_valid_fixtures
    fixtures = Dir[File.expand_path('../fixtures/lifecycle-valid-*.md', __dir__)]
    refute_empty(fixtures)

    fixtures.each do |fixture|
      with_workspace do |workspace|
        lifecycle = runner_for(workspace).send(:lifecycle_state, File.binread(fixture))
        assert_includes(%w[active complete abandoned], lifecycle, File.basename(fixture))
      end
    end
  end

  def test_ruby_lifecycle_parser_rejects_shared_invalid_fixtures
    fixtures = Dir[File.expand_path('../fixtures/lifecycle-invalid-*.md', __dir__)]
    refute_empty(fixtures)

    fixtures.each do |fixture|
      with_workspace do |workspace|
        assert_raises(DevSession::Error, File.basename(fixture)) do
          runner_for(workspace).send(:lifecycle_state, File.binread(fixture))
        end
      end
    end
  end

  def test_lifecycle_parser_rejects_invalid_utf8_and_oversized_input
    with_workspace do |workspace|
      runner = runner_for(workspace)
      assert_raises(DevSession::Error) do
        runner.send(:lifecycle_state, "---\nlifecycle: active\n---\n\xff".b)
      end
      assert_raises(DevSession::Error) do
        runner.send(
          :lifecycle_state,
          "---\nlifecycle: active\n---\n" + ('x' * DevSession::TRACKING_MAX_SIZE)
        )
      end
    end
  end

  def test_finalize_uses_only_front_matter_for_active_history
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      state = File.join(workspace, 'work', slug, 'state.md')
      set_lifecycle(workspace, slug, 'complete')
      File.write(
        state,
        state_with_body_lifecycle(File.read(state), 'active')
      )
      assert_git_success('git', 'init', '-b', 'master', workspace)
      configure_git_identity(workspace)
      assert_git_success('git', '-C', workspace, 'add', File.join('work', slug))
      assert_git_success('git', '-C', workspace, 'commit', '-m', 'pseudo active state')

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, slug, as_is: true)
      end

      assert_match(/no committed active lifecycle/, error.message)
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

  def test_stop_uses_only_front_matter_for_archived_lifecycle
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      commit_tracking(workspace, slug, lifecycle: 'complete')
      tmux = ManagedTmux.new(slug, workspace:)
      runner = runner_for(workspace, tmux:)
      finalize_core(runner, slug, as_is: true)
      state = File.join(workspace, 'archive', slug, 'state.md')
      content = File.read(state).sub('lifecycle: complete', 'lifecycle: active')
      File.write(state, state_with_body_lifecycle(content, 'complete'))
      commit_archive_move(workspace, slug)

      error = assert_raises(DevSession::Error) do
        runner.stop(slug, as_is: true)
      end

      assert_match(/not terminal: active/, error.message)
      refute(tmux.killed)
    end
  end

  def test_finalize_refuses_existing_archive
    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      FileUtils.mkdir_p(File.join(workspace, 'archive', slug))

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, 'demo', as_is: false)
      end

      assert_match(/archive already exists/, error.message)
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

  def test_finalize_refuses_a_dangling_archive_symlink
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      commit_tracking(workspace, slug, lifecycle: 'complete')
      FileUtils.mkdir_p(File.join(workspace, 'archive'))
      FileUtils.ln_s(
        File.join(workspace, 'missing-archive-target'),
        File.join(workspace, 'archive', slug)
      )

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, 'demo', as_is: false)
      end

      assert_match(/archive already exists/, error.message)
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

  def test_finalize_refuses_dirty_worktree_without_changing_session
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
      commit_tracking(workspace, slug, lifecycle: 'complete')
      path = File.join(workspace, 'worktrees', slug, 'sample')
      File.write(File.join(path, 'dirty.txt'), "dirty\n")
      tmux = ManagedTmux.new(slug, workspace:)

      error = assert_raises(DevSession::Error) do
        finalize_core(runner_for(workspace, tmux:), 'demo', as_is: false)
      end

      assert_match(/uncommitted changes/, error.message)
      refute(tmux.killed)
      assert(File.directory?(path))
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

  def test_finalize_refuses_a_clean_detached_worktree_head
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
      commit_tracking(workspace, slug, lifecycle: 'complete')
      path = File.join(workspace, 'worktrees', slug, 'sample')
      assert_git_success('git', '-C', path, 'switch', '--detach')
      configure_git_identity(path)
      File.write(File.join(path, 'detached.txt'), "unique commit\n")
      assert_git_success('git', '-C', path, 'add', 'detached.txt')
      assert_git_success('git', '-C', path, 'commit', '-m', 'detached work')
      detached_head = git_capture_success('git', '-C', path, 'rev-parse', 'HEAD').strip

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, 'demo', as_is: false)
      end

      assert_match(/detached HEAD/, error.message)
      assert(File.directory?(path))
      assert_equal(detached_head, git_capture_success('git', '-C', path, 'rev-parse', 'HEAD').strip)
    end
  end

  def test_worktree_remove_refuses_a_per_worktree_symbolic_ref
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

      path = File.join(workspace, 'worktrees', '2026-06-06-demo', 'sample')
      assert_git_success('git', '-C', path, 'symbolic-ref', 'HEAD', 'refs/worktree/private-save')
      configure_git_identity(path)
      File.write(File.join(path, 'saved.txt'), "saved commit\n")
      assert_git_success('git', '-C', path, 'add', 'saved.txt')
      assert_git_success('git', '-C', path, 'commit', '-m', 'private worktree commit')
      head = git_capture_success('git', '-C', path, 'rev-parse', 'HEAD').strip

      error = assert_raises(DevSession::Error) do
        runner.worktree_remove('demo', 'sample', as_is: false, force: false)
      end

      assert_match(/retained shared branch/, error.message)
      assert(File.directory?(path))
      assert_git_success('git', '-C', path, 'cat-file', '-e', "#{head}^{commit}")
    end
  end

  def test_finalize_refuses_a_symlinked_worktree_entry
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      commit_tracking(workspace, slug, lifecycle: 'complete')

      outside = File.join(workspace, 'outside-sample')
      bare = File.join(workspace, 'repos', 'sample.git')
      assert_git_success(
        'git',
        "--git-dir=#{bare}",
        'worktree',
        'add',
        '-b',
        'outside',
        outside,
        'master'
      )
      FileUtils.ln_s(outside, File.join(workspace, 'worktrees', slug, 'sample'))

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, 'demo', as_is: false)
      end

      assert_match(/unmanaged entries/, error.message)
      assert(File.directory?(outside))
      assert_git_success('git', '-C', outside, 'status', '--short')
    end
  end

  def test_finalize_refuses_a_symlinked_work_root
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      commit_tracking(workspace, slug, lifecycle: 'complete')

      work_root = File.join(workspace, 'work')
      outside_root = File.join(workspace, 'outside-work')
      FileUtils.mv(work_root, outside_root)
      FileUtils.ln_s(outside_root, work_root)

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, 'demo', as_is: false)
      end

      assert_match(/work root is a symlink/, error.message)
      assert(File.directory?(File.join(outside_root, slug)))
      assert(File.file?(File.join(outside_root, slug, 'state.md')))
      refute(File.exist?(File.join(workspace, 'archive', slug)))
    end
  end

  def test_finalize_uses_an_atomic_no_clobber_archive_move
    skip 'git is not available' unless command_available?('git')

    %i[directory symlink].each do |collision|
      with_workspace do |workspace|
        slug = '2026-06-06-demo'
        base_runner = runner_for(workspace)
        base_runner.ensure_tracking_files(slug)
        commit_tracking(workspace, slug, lifecycle: 'complete')
        source = File.join(workspace, 'work', slug)
        destination = File.join(workspace, 'archive', slug)

        command_runner = CallbackCommandRunner.new(
          out: StringIO.new,
          err: StringIO.new
        ) do |argv|
          next unless argv.first == 'mv' && argv.last != '--help'

          if collision == :directory
            FileUtils.mkdir_p(destination)
          else
            FileUtils.ln_s(File.join(workspace, 'collision-target'), destination)
          end
        end
        runner = DevSession::Runner.new(
          workspace:,
          command_runner:,
          tmux: NullTmux.new,
          out: StringIO.new,
          err: StringIO.new,
          today: TODAY
        )

        assert_raises(DevSession::Error) do
          finalize_core(runner, 'demo', as_is: false)
        end

        assert(File.directory?(source), "#{collision} collision moved the source")
        assert(File.file?(File.join(source, 'state.md')))
        if collision == :symlink
          assert(File.symlink?(destination))
        else
          assert_equal([], Dir.children(destination))
        end
      end
    end
  end

  def test_atomic_archive_move_syncs_both_parent_directories
    with_workspace do |workspace|
      source = File.join(workspace, 'work', '2026-06-06-demo')
      destination = File.join(workspace, 'archive', '2026-06-06-demo')
      FileUtils.mkdir_p(source)
      FileUtils.mkdir_p(File.dirname(destination))
      runner = runner_for(workspace)
      synced = []
      runner.define_singleton_method(:fsync_directory) { |path| synced << path }

      runner.send(:atomic_archive_move!, source, destination)

      assert_equal(
        [File.join(workspace, 'work'), File.join(workspace, 'archive')],
        synced
      )
      refute(File.exist?(source))
      assert(File.directory?(destination))
    end
  end

  def test_finalize_checks_atomic_move_support_before_worktree_cleanup
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      base_runner = runner_for(workspace)
      base_runner.worktree_add(
        'demo',
        'sample',
        as_is: false,
        name: nil,
        branch: nil,
        base: 'master',
        fetch: false
      )

      slug = '2026-06-06-demo'
      commit_tracking(workspace, slug, lifecycle: 'complete')
      path = File.join(workspace, 'worktrees', slug, 'sample')
      command_runner = CallbackCommandRunner.new(
        out: StringIO.new,
        err: StringIO.new
      ) do |argv|
        next unless argv.first == 'mv' && argv.last == '--help'

        raise DevSession::Error, 'atomic move options unavailable'
      end
      runner = DevSession::Runner.new(
        workspace:,
        command_runner:,
        tmux: NullTmux.new,
        out: StringIO.new,
        err: StringIO.new,
        today: TODAY
      )

      assert_raises(DevSession::Error) do
        finalize_core(runner, slug, as_is: true)
      end

      assert(File.directory?(path))
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

  def test_finalize_preflights_and_executes_one_archive_move_command
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      base_runner = runner_for(workspace)
      base_runner.ensure_tracking_files(slug)
      commit_tracking(workspace, slug, lifecycle: 'complete')
      move_commands = []
      command_runner = CallbackCommandRunner.new(
        out: StringIO.new,
        err: StringIO.new
      ) do |argv|
        move_commands << argv if argv.first == 'mv'
      end
      runner = DevSession::Runner.new(
        workspace:,
        command_runner:,
        tmux: NullTmux.new,
        out: StringIO.new,
        err: StringIO.new,
        today: TODAY
      )

      finalize_core(runner, slug, as_is: true)

      assert_equal(2, move_commands.length)
      move_commands.each do |argv|
        assert_equal(
          ['mv', *DevSession::ARCHIVE_MOVE_OPTIONS],
          argv.take(DevSession::ARCHIVE_MOVE_OPTIONS.length + 1)
        )
      end
      assert_equal('--help', move_commands.first.last)
      assert_equal(File.join(workspace, 'archive', slug), move_commands.last.last)
    end
  end

  def test_dev_session_serializes_commands_per_slug
    with_workspace do |workspace|
      runner = runner_for(workspace)
      slug = '2026-06-06-demo'
      other_slug = '2026-06-06-other'
      runner.ensure_tracking_files(slug)
      runner.ensure_tracking_files(other_slug)
      lock_root = File.join(workspace, 'worktrees', '.locks')
      FileUtils.mkdir_p(lock_root)
      lock_path = File.join(lock_root, "#{slug}.lock")

      File.open(lock_path, File::RDWR | File::CREAT, 0o600) do |lock|
        assert(lock.flock(File::LOCK_EX | File::LOCK_NB))

        waiting = Queue.new
        runner.define_singleton_method(:lifecycle_access_waiting) { |_slug| waiting << true }
        worker = Thread.new { runner.delete(slug, as_is: true, force: false) }
        Timeout.timeout(5) { waiting.pop }
        assert(worker.alive?)
        other_runner = runner_for(workspace)
        other_runner.delete(other_slug, as_is: true, force: false)
        refute(File.exist?(File.join(workspace, 'worktrees', other_slug)))
        lock.flock(File::LOCK_UN)
        Timeout.timeout(5) { worker.value }
      end

      refute(File.exist?(File.join(workspace, 'worktrees', slug)))
    end
  end

  def test_finalize_refuses_unmanaged_worktree_group_entries
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      commit_tracking(workspace, slug, lifecycle: 'complete')
      FileUtils.mkdir_p(File.join(workspace, 'worktrees', slug, 'cache'))

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, 'demo', as_is: false)
      end

      assert_match(/contains unmanaged entries/, error.message)
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

  def test_finalize_refuses_a_registered_git_worktree_missing_from_manifest
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      create_bare_repo(workspace, 'sample')
      repository = File.join(workspace, 'repos', 'sample.git')
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      runner.send(:ensure_portal_manifest, slug)
      path = File.join(workspace, 'worktrees', slug, 'sample')
      assert_git_success('git', "--git-dir=#{repository}", 'worktree', 'add', path, 'master')
      commit_tracking(workspace, slug, lifecycle: 'complete')

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, slug, as_is: true)
      end

      assert_match(/missing from the portal manifest/, error.message)
      assert(File.directory?(path))
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

  def test_finalize_refuses_a_worktree_from_outside_canonical_repositories
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      commit_tracking(workspace, slug, lifecycle: 'complete')

      Dir.mktmpdir('external-dev-session-repository') do |external|
        FileUtils.mkdir_p(File.join(external, 'repos'))
        create_bare_repo(external, 'sample')
        bare = File.join(external, 'repos', 'sample.git')
        path = File.join(workspace, 'worktrees', slug, 'external')
        assert_git_success('git', "--git-dir=#{bare}", 'worktree', 'add', path, 'master')

        error = assert_raises(DevSession::Error) do
          finalize_core(runner, slug, as_is: true)
        end

        assert_match(/outside the canonical repository root/, error.message)
        assert(File.directory?(path))
      end
    end
  end

  def test_finalize_refuses_unmanaged_tmux_session
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      commit_tracking(workspace, slug, lifecycle: 'complete')

      error = assert_raises(DevSession::Error) do
        finalize_core(
          runner_for(workspace, tmux: UnmanagedTmux.new(slug)),
          'demo',
          as_is: false
        )
      end

      assert_match(/not managed/, error.message)
      assert(File.directory?(File.join(workspace, 'work', slug)))
    end
  end

end
