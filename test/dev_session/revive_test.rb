# frozen_string_literal: true

require_relative '../support/dev_session_test_case'
require_relative '../support/pi_creation_fixture'

class DevSessionTest < Minitest::Test
  include PiCreationFixture

  def test_snajpagent_revive_routes_the_archived_operation_to_one_successor
    with_workspace do |workspace|
      runner = runner_for(workspace)
      calls = []
      runner.define_singleton_method(:load_portal_manifest) do |*, **|
        { 'schema' => 8, 'backend' => { 'kind' => 'snajpagent', 'contract' => 1 } }
      end
      runner.define_singleton_method(:snajpagent_archive_command) do |*args, **keywords|
        calls << [args, keywords]
      end
      runner.send(:snajpagent_revive_runtime!, 'managed', {
                    'archive_operation_id' => 'a' * 64,
                    'operation_id' => 'b' * 64
                  })
      assert_equal(
        [[['revive-continue', 'managed', 'a' * 64], { revive_operation_id: 'b' * 64 }]],
        calls
      )
    end
  end

  def test_snajpagent_revive_keeps_schema_eight_and_retries_the_original_operation
    assert_snajpagent_revive_tracking
  end

  def test_snajpagent_revive_rechecks_saved_archived_source_before_binding
    assert_snajpagent_revive_tracking(interrupt_before_bind: true)
  end

  def test_snajpagent_revive_rechecks_the_moved_tracking_write_order_before_binding
    assert_snajpagent_revive_tracking(interrupted_move: :rename)
    assert_snajpagent_revive_tracking(interrupted_move: :state)
  end

  def test_snajpagent_fork_revive_preserves_fork_provenance_after_lost_reply
    assert_snajpagent_revive_tracking(fork: true)
  end

  def test_snajpagent_cold_only_upload_stays_archived_when_revive_preflight_holds
    assert_snajpagent_revive_tracking(cold_only: true)
  end

  def test_snajpagent_cohort_revive_keeps_the_original_operation_after_lost_reply
    assert_snajpagent_revive_tracking(cohort: true)
  end

  def test_sensitive_snajpagent_solo_revive_keeps_the_original_operation_after_lost_reply
    assert_snajpagent_revive_tracking(sensitive: true)
  end

  def test_sensitive_snajpagent_full_revive_keeps_the_original_operation_after_lost_reply
    assert_snajpagent_revive_tracking(cohort: true, sensitive: true)
  end

  def assert_snajpagent_revive_tracking(fork: false, cold_only: false, cohort: false, sensitive: false,
                                       interrupt_before_bind: false, interrupted_move: nil)
    with_workspace do |workspace|
      slug = '2026-06-06-managed-revive'
      archive_operation = 'a' * 64
      revive_operation = 'b' * 64
      sealed_archive = 'c' * 64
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
        assert_git_success('git', '-C', workspace, 'commit', '--allow-empty', '-m', 'fixture base')
        initial_head = git_capture_success('git', '-C', workspace, 'rev-parse', 'HEAD')
        runner.send(:select_sensitivity!, slug, requested: true)
      end
      runner.ensure_tracking_files(slug)
      commit_terminal_tracking_only(workspace, slug, lifecycle: 'active') unless sensitive
      manifest = {
        'schema' => 8, 'slug' => slug, 'backend' => {'kind' => 'snajpagent', 'contract' => 1, 'session_incarnation' => 'd' * 64},
        'repositories' => [], 'creation' => {'state' => 'ready', 'goal_sha256' => 'e' * 64, 'initial_goal_sent' => true}
      }
      if fork
        manifest['creation'] = {'state' => 'ready'}
        manifest['forked_from'] = '2026-06-05-fork-parent'
      elsif cold_only
        manifest['creation']['goal_sha256'] = Digest::SHA256.hexdigest('')
      end
      manifest['sensitive'] = true if sensitive
      runner.send(:write_portal_manifest, slug, manifest, snajpagent_new: true)
      runner.instance_variable_set(:@explicit_archive_operation_id, archive_operation)
      runner.send(:finalize_portal_manifest, slug, nil, finalized_at: '2026-06-06T00:00:00Z')
      runner.remove_instance_variable(:@explicit_archive_operation_id)
      set_lifecycle(workspace, slug, 'archived')
      archived = File.join(workspace, 'archive', slug)
      FileUtils.mkdir_p(File.dirname(archived))
      File.rename(File.join(workspace, 'work', slug), archived)
      Dir.rmdir(File.join(workspace, 'worktrees', slug))
      archive_portal = File.join(archived, 'portal.yml')
      archive_bytes = File.binread(archive_portal)
      local_archive = !sensitive && (fork || cohort)
      marker_path = runner.send(:sensitivity_file, slug)
      if sensitive
        active_marker = runner.send(:sensitivity_record, slug)
        archived_marker = active_marker.merge('archived' => true)
        runner.send(:write_sensitivity_record!, slug, archived_marker)
        error = assert_raises(DevSession::Error) { runner.send(:validate_archive_committed!, slug) }
        assert_equal("unsupported portal manifest: #{archive_portal}", error.message)
      elsif local_archive
        runner.save_tracking_transition!(slug, {
          'schema' => 6, 'operation_id' => archive_operation, 'mode' => 'archived',
          'target_tracking_sha256' => runner.send(:tracking_tree_sha256, archived)
        }, direction: 'archive')
        assert_equal(%w[archive pending], runner.tracking_sync_receipt(slug).values_at('direction', 'state'))
        error = assert_raises(DevSession::Error) { runner.send(:locally_archived_tracking?, slug) }
        assert_equal("unsupported portal manifest: #{archive_portal}", error.message)
      else
        commit_archive_move(workspace, slug)
      end

      binding_dir = WorkspaceSessionBackends.binding_directory(state, workspace)
      FileUtils.mkdir_p(binding_dir, mode: 0700)
      binding = {
        'schema' => 1, 'workspace' => workspace, 'slug' => slug, 'backend' => 'snajpagent', 'backend_contract' => 1,
        'session_incarnation' => 'd' * 64, 'creation_receipt_id' => 'f' * 64, 'revision' => 3, 'state' => 'ready',
        'conversations' => [{'address' => 'lead', 'incarnation' => 'a' * 64, 'native_id' => '1' * 32, 'state' => 'ready'}]
      }
      if cohort
        addresses = sensitive ? %w[architect0 implementer0 implementer1 observer0 reviewer0] : %w[implementer0]
        binding['revision'] += 2 * addresses.length
        addresses.each_with_index do |address, index|
          binding['conversations'] << {
            'address' => address, 'incarnation' => (index + 2).to_s * 64, 'native_id' => (index + 2).to_s * 32, 'state' => 'ready'
          }
        end
      end
      File.write(File.join(binding_dir, slug + '.json'), JSON.generate(binding), perm: 0600)
      roster = runner.send(:direct_team_state_path, slug)
      FileUtils.mkdir_p(File.dirname(roster), mode: 0700)
      File.write(roster, '{}', perm: 0600) unless cohort
      recovery = File.join(state, 'archived-worktrees', File.basename(File.dirname(roster)), slug, archive_operation)
      FileUtils.mkdir_p(recovery, mode: 0700)
      File.write(File.join(recovery, 'inventory.json'), JSON.generate('schema' => 3, 'worktrees' => []), perm: 0600)
      journal_path = runner.send(:lifecycle_journal_file, slug, 'revive')
      calls = File.join(workspace, 'helper-calls')
      preflight_hold = File.join(workspace, 'hold-preflight')
      helper = File.join(package, 'bin', 'workspace-portal')
      FileUtils.mkdir_p(File.dirname(helper))
      File.write(helper, <<~RUBY, perm: 0700)
        #!#{RbConfig.ruby}
        require 'json'
        verb, action, *remainder = ARGV
        moved = remainder.first == '--moved-tracking'
        remainder.shift if moved
        operation = remainder.shift
        flags = remainder.each_slice(2).to_h
        abort unless verb == 'snajpagent-runtime' && operation == #{revive_operation.inspect} &&
          flags.fetch('--operation-id') == #{archive_operation.inspect} && flags.fetch('--slug') == #{slug.inspect}
        abort unless flags.values_at('--package-root', '--host-profile') == [#{package.inspect}, #{profile.inspect}]
        %w[transition creation runtime].each { |name| IO.for_fd(Integer(flags.fetch('--' + name + '-fd')), autoclose: false).stat }
        File.open(#{calls.inspect}, 'a') { |file| file.puts(moved ? 'revive-preflight-moved' : action) }
        if action == 'revive-preflight'
          exit 8 if #{cold_only} || File.exist?(#{preflight_hold.inspect})
          puts JSON.generate('schema' => 1, 'archive_sha256' => #{sealed_archive.inspect})
        elsif action == 'revive-continue'
          journal = JSON.parse(File.read(#{journal_path.inspect}))
          abort unless journal.values_at('schema', 'phase', 'snajpagent_archive_sha256') == [7, 'runtime_starting', #{sealed_archive.inspect}]
          abort if #{sensitive} && JSON.parse(File.read(#{marker_path.inspect})) != #{active_marker.inspect}
          exit 9 if File.readlines(#{calls.inspect}, chomp: true).count(action) == 1
          puts JSON.generate('schema' => 1, 'operation_id' => operation, 'status' => 'resumed')
        else
          abort
        end
      RUBY
      File.symlink(package, profile)
      transition_path = File.join(state, 'transition.lock')
      File.open(transition_path, File::RDWR | File::CREAT, 0600) do |file|
        file.flock(File::LOCK_SH)
        invocation = DevSession::CommunicationInvocation.new(file:, path: transition_path, package:, profile:)
        revive = -> { runner.revive(slug, as_is: true, operation_id: revive_operation) }
        runner.with_communication_invocation(invocation) do
          assert_raises(DevSession::Error, &revive)
          assert_equal(archive_bytes, File.binread(archive_portal))
          refute(File.exist?(journal_path))
          refute(File.exist?(calls))
        end
        if cohort
          File.write(roster, JSON.generate('schema' => 6, 'revision' => binding['revision'] - 3), perm: 0600)
        else
          File.unlink(roster)
        end
        if sensitive
          denied = assert_raises(DevSession::Error, &revive)
          assert_equal('managed snajpagent archive requires its installed admission', denied.message)
          assert_equal(archive_bytes, File.binread(archive_portal))
          assert_equal(archived_marker, runner.send(:sensitivity_record, slug))
          refute(File.exist?(journal_path))
          refute(File.exist?(calls))
        end
        runner.with_communication_invocation(invocation) do
          expected_calls = %w[revive-preflight revive-preflight revive-continue revive-preflight-moved revive-continue]
          if sensitive
            assert_sensitive_snajpagent_revive_holds(runner, revive, slug, archived_marker, calls:, preflight_hold:)
          elsif cohort
            assert_equal({lifecycle: 'archived', pending: false}, runner.revive_confirmation(slug))
            receipt = runner.tracking_sync_receipt(slug)
            File.write(preflight_hold, '')
            held = assert_raises(DevSession::CommandError, &revive)
            assert_equal(8, held.status.exitstatus, held.message)
            assert_equal(receipt, runner.tracking_sync_receipt(slug))
            assert_equal(archive_bytes, File.binread(archive_portal))
            refute(File.exist?(journal_path))
            refute(File.exist?(File.join(workspace, 'work', slug)))
            File.unlink(preflight_hold)
            expected_calls.unshift('revive-preflight')

            runner.send(:write_tracking_sync!, slug, receipt.merge('operation_id' => '9' * 64))
            changed_receipt = assert_raises(DevSession::Error, &revive)
            assert_equal('archive move must be committed before stopping the session', changed_receipt.message)
            refute(File.exist?(journal_path))
            runner.send(:write_tracking_sync!, slug, receipt)
            expected_calls.unshift('revive-preflight')
          end
          if cold_only
            held = assert_raises(DevSession::CommandError, &revive)
            assert_equal(8, held.status.exitstatus, held.message)
            assert_equal(['revive-preflight'], File.readlines(calls, chomp: true))
            assert_equal(archive_bytes, File.binread(archive_portal))
            refute(File.exist?(journal_path))
            refute(File.exist?(File.join(workspace, 'work', slug)))
            next
          end

          if local_archive
            File.binwrite(archive_portal, archive_bytes + "# changed after local archive\n")
            changed = assert_raises(DevSession::Error, &revive)
            assert_equal("locally archived tracking changed: #{slug}", changed.message)
            refute(File.exist?(journal_path))
            refute(File.exist?(File.join(workspace, 'work', slug)))
            File.binwrite(archive_portal, archive_bytes)
            expected_calls.unshift('revive-preflight')
          end

          if interrupt_before_bind
            coordination = runner.send(:coordination_store)
            bind = coordination.method(:bind_revival)
            bindings = 0
            coordination.define_singleton_method(:bind_revival) do |*args, **kwargs, &publish|
              bindings += 1
              raise DevSession::Error, 'fixture interrupted before bind' if bindings == 2

              bind.call(*args, **kwargs, &publish)
            end
            stopped = assert_raises(DevSession::Error, &revive)
            assert_equal('fixture interrupted before bind', stopped.message)
            prepared = File.binread(journal_path)
            assert_equal('prepared', JSON.parse(prepared).fetch('phase'))
            File.write(preflight_hold, '')
            held = assert_raises(DevSession::CommandError, &revive)
            assert_equal(8, held.status.exitstatus)
            assert_equal(2, bindings)
            assert_equal(prepared, File.binread(journal_path))
            assert_equal(archive_bytes, File.binread(archive_portal))
            refute(File.exist?(File.join(workspace, 'work', slug)))
            File.unlink(preflight_hold)
            expected_calls.unshift('revive-preflight', 'revive-preflight')
          end

          if interrupted_move
            moved_calls = assert_snajpagent_moved_revive_tracking(runner, revive, slug, journal_path, archive_bytes,
                                                                  YAML.dump(manifest), calls, preflight_hold, interrupted_move)
            expected_calls.insert(expected_calls.index('revive-continue'), *moved_calls)
          end

          interruption = assert_raises(DevSession::CommandError, &revive)
          assert_equal(9, interruption.status.exitstatus, interruption.message)
          journal = JSON.parse(File.read(journal_path))
          assert_equal([revive_operation, 'runtime_starting', sealed_archive], journal.values_at('operation_id', 'phase', 'snajpagent_archive_sha256'))
          revived = YAML.safe_load_file(File.join(workspace, 'work', slug, 'portal.yml'))
          assert_equal(manifest, revived)
          assert_equal(active_marker, runner.send(:sensitivity_record, slug)) if sensitive

          assert_raises(DevSession::Error) { runner.revive(slug, as_is: true, operation_id: '9' * 64) }
          err = StringIO.new
          cli = DevSession::CLI.new(['revive', slug, '--as-is'], out: StringIO.new, err:)
          cli.define_singleton_method(:runner) { runner }
          assert_equal(0, cli.run, err.string)
          refute(File.exist?(journal_path))
          if local_archive
            assert_equal([revive_operation, 'revive', 'pending'],
                         runner.tracking_sync_receipt(slug).values_at('operation_id', 'direction', 'state'))
          end
          if sensitive
            assert_equal(active_marker, runner.send(:sensitivity_record, slug))
            assert_equal(initial_head, git_capture_success('git', '-C', workspace, 'rev-parse', 'HEAD'))
            paths = ["work/#{slug}/portal.yml", "archive/#{slug}/portal.yml", "worktrees/.locks/#{slug}.revive.json"]
            paths.each { |path| assert_git_success('git', '-C', workspace, 'check-ignore', '--quiet', '--', path) }
            assert_empty(git_capture_success('git', '-C', workspace, 'ls-files', '--', *paths))
            assert_nil(runner.tracking_sync_receipt(slug))
          end
          assert_equal(expected_calls, File.readlines(calls, chomp: true))
        end
      end
    end
  end

  def assert_snajpagent_moved_revive_tracking(runner, revive, slug, journal_path, archive_portal, target_portal,
                                             calls, preflight_hold, interrupted_move)
    coordination = runner.send(:coordination_store)
    bind = coordination.method(:bind_revival)
    bindings = 0
    coordination.define_singleton_method(:bind_revival) do |*args, **kwargs, &publish|
      bindings += 1
      bind.call(*args, **kwargs, &publish)
    end
    if interrupted_move == :rename
      move = runner.method(:atomic_archive_move!)
      runner.define_singleton_method(:atomic_archive_move!) do |*args|
        move.call(*args)
        raise DevSession::Error, 'fixture interrupted after rename'
      end
    else
      write = runner.method(:finish_revive_file!)
      runner.define_singleton_method(:finish_revive_file!) do |path, *args, **kwargs, &transform|
        write.call(path, *args, **kwargs, &transform)
        raise DevSession::Error, 'fixture interrupted after state' if File.basename(path) == 'state.md'
      end
    end
    stopped = assert_raises(DevSession::Error, &revive)
    assert_equal("fixture interrupted after #{interrupted_move}", stopped.message)
    runner.singleton_class.remove_method(interrupted_move == :rename ? :atomic_archive_move! : :finish_revive_file!)
    prepared = File.binread(journal_path)
    journal = JSON.parse(prepared)
    assert_equal('prepared', journal.fetch('phase'))
    directory = File.join(runner.workspace, 'work', slug)
    state_path = File.join(directory, 'state.md')
    portal_path = File.join(directory, 'portal.yml')
    state = File.binread(state_path)
    assert_equal(archive_portal, File.binread(portal_path))
    assert_equal(journal.fetch(interrupted_move == :rename ? 'state_sha256' : 'target_state_sha256'), Digest::SHA256.hexdigest(state))
    refute(File.exist?(File.join(runner.workspace, 'archive', slug)))

    if interrupted_move == :rename
      # Matching contents at a misplaced directory must never grant the bind
      # or write authority of the actual work placement.
      misplaced = File.join(runner.workspace, 'misplaced-tracking')
      File.rename(directory, misplaced)
      File.symlink(misplaced, directory)
      blocked = assert_raises(DevSession::Error, &revive)
      assert_equal(2, bindings)
      assert_equal("work directory is a symlink: #{directory}", blocked.message)
      blocked = assert_raises(DevSession::Error) { runner.send(:finish_revive_tracking!, slug, journal) }
      assert_equal("work directory is a symlink: #{directory}", blocked.message)
      assert_equal(prepared, File.binread(journal_path))
      assert_equal(state, File.binread(File.join(misplaced, 'state.md')))
      assert_equal(archive_portal, File.binread(File.join(misplaced, 'portal.yml')))
      File.unlink(directory)
      File.rename(misplaced, directory)

      misplaced_portal = File.join(runner.workspace, 'misplaced-portal.yml')
      File.rename(portal_path, misplaced_portal)
      File.symlink(misplaced_portal, portal_path)
      blocked = assert_raises(DevSession::Error, &revive)
      assert_equal("portal manifest is a symlink: #{portal_path}", blocked.message)
      assert_equal(2, bindings)
      assert_equal(prepared, File.binread(journal_path))
      assert_equal(archive_portal, File.binread(misplaced_portal))
      File.unlink(portal_path)
      File.rename(misplaced_portal, portal_path)
    end

    File.write(preflight_hold, '')
    held = assert_raises(DevSession::CommandError, &revive)
    assert_equal(8, held.status.exitstatus, held.message)
    assert_equal(2, bindings)
    assert_equal(prepared, File.binread(journal_path))
    assert_equal(state, File.binread(state_path))
    assert_equal(archive_portal, File.binread(portal_path))
    File.unlink(preflight_hold)
    moved_calls = %w[revive-preflight-moved revive-preflight-moved revive-preflight-moved]
    return moved_calls if interrupted_move == :state

    assert_equal(journal.fetch('target_portal_sha256'), Digest::SHA256.hexdigest(target_portal))
    File.binwrite(portal_path, target_portal)
    prior_calls = File.binread(calls)
    held = assert_raises(DevSession::Error, &revive)
    assert_equal("invalid managed snajpagent revive tracking order: #{slug}", held.message)
    assert_equal(2, bindings)
    assert_equal(prior_calls, File.binread(calls))
    assert_equal(prepared, File.binread(journal_path))
    assert_equal(state, File.binread(state_path))
    assert_equal(target_portal, File.binread(portal_path))
    File.binwrite(portal_path, archive_portal)
    moved_calls
  end

  def assert_sensitive_snajpagent_revive_holds(runner, revive, slug, archived_marker, calls:, preflight_hold:)
    archive_portal = File.join(runner.workspace, 'archive', slug, 'portal.yml')
    archive_bytes = File.binread(archive_portal)
    journal_path = runner.send(:lifecycle_journal_file, slug, 'revive')
    marker_path = runner.send(:sensitivity_file, slug)
    [nil, archived_marker.merge('archived' => false), archived_marker.merge('slug' => 'wrong-slug')].each do |marker|
      if marker
        runner.send(:write_sensitivity_record!, slug, marker)
      else
        File.unlink(marker_path)
      end
      before = File.binread(marker_path) if marker
      assert_raises(DevSession::Error, &revive)
      assert_equal(archive_bytes, File.binread(archive_portal))
      refute(File.exist?(journal_path))
      refute(File.exist?(File.join(runner.workspace, 'work', slug)))
      if marker
        assert_equal(before, File.binread(marker_path))
      else
        refute(File.exist?(marker_path))
      end
      refute_includes(File.readlines(calls, chomp: true), 'revive-continue') if File.exist?(calls)
    end
    runner.send(:write_sensitivity_record!, slug, archived_marker)
    File.write(preflight_hold, '')
    held = assert_raises(DevSession::CommandError, &revive)
    assert_equal(8, held.status.exitstatus, held.message)
    assert_equal(archive_bytes, File.binread(archive_portal))
    assert_equal(archived_marker, runner.send(:sensitivity_record, slug))
    refute(File.exist?(journal_path))
    File.unlink(preflight_hold)
    File.unlink(calls)
  end

  def test_pi_lifecycle_revive_retry_uses_one_frozen_successor_without_create_or_send
    with_workspace do |workspace|
      f = pi_lifecycle_fixture(workspace)
      runner, slug = f.values_at(:runner, :slug)
      runner.archive(slug, as_is: true, explicit: true, operation_id: '4' * 64)
      File.write(File.join(f[:fixture_dir], 'fail-restore'), '')
      operation = '6' * 64
      assert_raises(DevSession::Error) { runner.revive(slug, as_is: true, operation_id: operation) }
      path = runner.send(:lifecycle_journal_file, slug, 'revive')
      journal = JSON.parse(File.read(path))
      assert_equal(6, journal['schema'])
      assert_equal(operation, journal['operation_id'])
      assert_equal(f[:capture]['members'], journal['pi']['members'])
      successor = journal.fetch('pi').fetch('successor')
      runner.revive(slug, as_is: true, operation_id: operation)
      manifest = YAML.safe_load(File.read(File.join(workspace, 'work', slug, 'portal.yml')))
      assert_equal(5, manifest['schema'])
      assert_equal('a' * 64, manifest.dig('backend', 'session_incarnation'))
      assert_equal('ready', manifest.dig('creation', 'state'))
      refute(manifest.key?('archive_operation_id'))
      refute(manifest.key?('finalized_at'))
      calls = pi_lifecycle_calls(f)
      assert_equal(1, calls.count { |c| c['action'] == 'prepare-restore' })
      restored = calls.select { |c| c['action'] == 'restore' }
      assert_equal(2, restored.length)
      assert(restored.all? { |c| c['inherited'] && c['capture']['successor'] == successor && c['journal']['operation_id'] == operation })
      f[:audit].each { |name, bytes| assert_equal(bytes, File.binread(name)) }
      assert_equal(f[:capture]['authority'], JSON.parse(File.read(f[:authority])))
      refute(File.exist?(path))
    end
  end

  def test_revive_retries_content_and_legacy_record_digests
    [false, true].each do |legacy|
      with_workspace do |workspace|
        slug = '2026-06-06-revive-digest'
        archived_runner(workspace, slug)
        configure_workspace_origin(workspace)
        runner = runner_for(workspace)
        runner.define_singleton_method(:start) { |*, **| nil }
        if legacy
          runner.define_singleton_method(:tracking_tree_sha256) do |root, **keywords|
            super(root, **keywords, legacy_permissions: true)
          end
        end
        runner.send(:prepare_revive_journal!, slug, 'complete')
        runner.singleton_class.remove_method(:tracking_tree_sha256) if legacy
        File.rename(File.join(workspace, 'archive', slug), File.join(workspace, 'work', slug))
        unless legacy
          Dir[File.join(workspace, 'work', slug, '*')].each { |path| File.chmod(0o600, path) if File.file?(path) }
        end
        runner.revive(slug, as_is: true)
        assert_match(/\A---\nlifecycle: active\n---/, File.read(File.join(workspace, 'work', slug, 'state.md')))
        refute(File.exist?(runner.send(:lifecycle_journal_file, slug, 'revive')))
      end
    end
  end

  def test_revive_commits_tracking_before_starting_the_runtime
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-revive'
      base = runner_for(workspace)
      base.ensure_tracking_files(slug)
      manifest = base.send(:ensure_portal_manifest, slug, tracking_only: true)
      manifest['codex'] = {
        'thread_id' => 'retained-root', 'socket_path' => '/run/test/codex.sock',
        'client_version' => '0.160.0'
      }
      base.send(:write_portal_manifest, slug, manifest)
      commit_tracking(workspace, slug, lifecycle: 'complete')
      finalize_core(base, slug, as_is: true)
      commit_archive_move(workspace, slug)
      configure_workspace_origin(workspace)
      starts = []
      runner_class = Class.new(DevSession::Runner) do
        define_method(:start) do |input, **options|
          starts << [input, options, git_capture(['git', '-C', workspace, 'log', '-1', '--format=%s']).strip]
        end
      end
      runner = runner_class.new(
        workspace:, tmux: NullTmux.new, out: StringIO.new, err: StringIO.new,
        today: TODAY, env: { 'XDG_STATE_HOME' => File.join(workspace, '.xdg-state') }
      )

      runner.revive(slug, as_is: true)

      assert(File.directory?(File.join(workspace, 'work', slug)))
      refute(File.exist?(File.join(workspace, 'archive', slug)))
      assert_match(
        /\A---\nlifecycle: active\n---/,
        File.read(File.join(workspace, 'work', slug, 'state.md'))
      )
      assert_equal(1, starts.length)
      assert_equal(false, starts.fetch(0).fetch(1).fetch(:allow_empty_thread))
      assert_equal(false, starts.fetch(0).fetch(1).fetch(:exclusive))
      assert_equal("workspace: revive #{slug}", starts.fetch(0).fetch(2))
      revived = YAML.safe_load(File.read(File.join(workspace, 'work', slug, 'portal.yml')))
      assert_equal('retained-root', revived.dig('codex', 'thread_id'))
      refute(revived.key?('creation'))
      assert_equal(
        "workspace: revive #{slug}",
        git_capture_success('git', '-C', workspace, 'log', '-1', '--format=%s').strip
      )
      refute(File.exist?(runner.send(:lifecycle_journal_file, slug, 'revive')))
    end
  end

  def test_revive_retains_its_journal_until_the_automatic_archive_reset_succeeds
    with_workspace do |workspace|
      slug = '2026-06-06-revive-sidecar'
      base = runner_for(workspace)
      base.ensure_tracking_files(slug)
      base.send(:ensure_portal_manifest, slug, tracking_only: true)
      commit_tracking(workspace, slug, lifecycle: 'complete')
      finalize_core(base, slug, as_is: true)
      commit_archive_move(workspace, slug)
      configure_workspace_origin(workspace)
      runner = runner_for(workspace)
      runner.define_singleton_method(:start) { |*, **| nil }
      store = runner.auto_archive_store
      previous = { 'slug' => slug, 'identity' => 'retained-thread', 'hold' => true }
      store.write("session-#{slug}", previous)
      path = File.join(store.root, "session-#{slug}.json")
      File.write(path, 'invalid JSON')
      assert_raises(WorkspaceAutoArchive::Error) { runner.revive(slug, as_is: true) }
      journal = runner.send(:lifecycle_journal_file, slug, 'revive')
      assert_equal('runtime_started', JSON.parse(File.read(journal))['phase'])
      store.write("session-#{slug}", previous)
      runner.revive(slug, as_is: true)
      refute(File.exist?(journal))
      assert(store.session(slug)['hold'])
      assert(store.session(slug)['reset_at'])
    end
  end

  def test_revive_does_not_create_a_blank_thread_for_a_current_manifest
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-current-no-thread'
      base = runner_for(workspace)
      base.ensure_tracking_files(slug)
      base.send(:ensure_portal_manifest, slug)
      commit_tracking(workspace, slug, lifecycle: 'complete')
      finalize_core(base, slug, as_is: true)
      commit_archive_move(workspace, slug)
      configure_workspace_origin(workspace)
      starts = []
      runner_class = Class.new(DevSession::Runner) do
        define_method(:start) { |input, **options| starts << [input, options] }
      end
      runner = runner_class.new(
        workspace:, tmux: NullTmux.new, out: StringIO.new, err: StringIO.new,
        today: TODAY, env: { 'XDG_STATE_HOME' => File.join(workspace, '.xdg-state') }
      )

      runner.revive(slug, as_is: true)

      assert_empty(starts)
      manifest = YAML.safe_load(
        File.read(File.join(workspace, 'work', slug, 'portal.yml'))
      )
      assert_nil(manifest.dig('codex', 'thread_id'))
      refute(File.exist?(runner.send(:lifecycle_journal_file, slug, 'revive')))
    end
  end

  def test_revive_resumes_an_interrupted_archive_to_work_transition
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-revive-interrupted'
      archived_runner(workspace, slug)
      configure_workspace_origin(workspace)
      runner_class = Class.new(DevSession::Runner) do
        define_method(:start) { |_input, **_options| nil }
      end
      runner = runner_class.new(
        workspace:, tmux: NullTmux.new, out: StringIO.new, err: StringIO.new,
        today: TODAY, env: { 'XDG_STATE_HOME' => File.join(workspace, '.xdg-state') }
      )
      runner.send(:prepare_revive_journal!, slug, 'complete')
      File.rename(
        File.join(workspace, 'archive', slug),
        File.join(workspace, 'work', slug)
      )

      runner.revive(slug, as_is: true)

      assert_match(
        /\A---\nlifecycle: active\n---/,
        File.read(File.join(workspace, 'work', slug, 'state.md'))
      )
      refute(File.exist?(runner.send(:lifecycle_journal_file, slug, 'revive')))
      assert_equal(
        "workspace: revive #{slug}",
        git_capture_success('git', '-C', workspace, 'log', '-1', '--format=%s').strip
      )
    end
  end

  def test_revive_retry_uses_durable_abandoned_confirmation_after_tracking_move
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-revive-abandoned-retry'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      runner.send(:ensure_portal_manifest, slug)
      commit_tracking(workspace, slug, lifecycle: 'abandoned')
      finalize_core(runner, slug, as_is: true)
      commit_archive_move(workspace, slug)
      configure_workspace_origin(workspace)

      journal = runner.send(
        :prepare_revive_journal!, slug, 'abandoned', abandoned_confirmed: true
      )
      runner.send(:finish_revive_tracking!, slug, journal)

      assert_equal(
        { lifecycle: 'abandoned', pending: true },
        runner.revive_confirmation(slug, as_is: true)
      )
      runner.revive(slug, as_is: true, allow_abandoned: false)

      assert_match(
        /\A---\nlifecycle: active\n---/,
        File.read(File.join(workspace, 'work', slug, 'state.md'))
      )
      refute(File.exist?(runner.send(:lifecycle_journal_file, slug, 'revive')))
    end
  end

  def test_revive_rejects_tracking_edits_after_the_restore_move
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-revive-tree-change'
      archived_runner(workspace, slug)
      configure_workspace_origin(workspace)
      runner = runner_for(workspace)
      journal = runner.send(:prepare_revive_journal!, slug, 'complete')
      runner.send(:finish_revive_tracking!, slug, journal)
      File.write(File.join(workspace, 'work', slug, 'unexpected.txt'), "changed\n")

      error = assert_raises(DevSession::Error) do
        runner.revive(slug, as_is: true)
      end

      assert_includes(error.message, 'revived tracking changed during recovery')
      assert(File.exist?(runner.send(:lifecycle_journal_file, slug, 'revive')))
    end
  end

  def test_revive_recovery_rejects_dirty_tracking_after_commit
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-revive-dirty-commit'
      archived_runner(workspace, slug)
      configure_workspace_origin(workspace)
      runner = runner_for(workspace)
      journal = runner.send(:prepare_revive_journal!, slug, 'complete')
      runner.send(:finish_revive_tracking!, slug, journal)
      runner.send(
        :commit_tracking_transition!, slug, direction: 'revive', mode: 'complete'
      )
      runner.send(:advance_revive!, slug, journal, 'tracking_committed')
      File.open(File.join(workspace, 'work', slug, 'plan.md'), 'a') do |file|
        file.write("\nUncommitted change.\n")
      end

      error = assert_raises(DevSession::Error) do
        runner.revive(slug, as_is: true)
      end

      assert_includes(error.message, 'committed revive tracking differs')
      assert(File.exist?(runner.send(:lifecycle_journal_file, slug, 'revive')))
    end
  end

  def test_finalize_rejects_an_unmerged_legacy_worktree_without_a_manifest
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      slug = '2026-06-06-legacy'
      runner = runner_for(workspace)
      runner.worktree_add(
        slug, 'sample', as_is: true, name: nil, branch: nil,
        base: 'master', fetch: false
      )
      path = File.join(workspace, 'worktrees', slug, 'sample')
      File.unlink(File.join(workspace, 'work', slug, 'portal.yml'))
      configure_git_identity(path)
      File.write(File.join(path, 'feature.txt'), "unmerged legacy feature\n")
      assert_git_success('git', '-C', path, 'add', 'feature.txt')
      assert_git_success('git', '-C', path, 'commit', '-m', 'unmerged legacy feature')
      repository = File.join(workspace, 'repos', 'sample.git')
      assert_git_success(
        'git', "--git-dir=#{repository}", 'push', 'origin',
        "refs/heads/#{slug}:refs/heads/#{slug}"
      )
      commit_tracking(workspace, slug, lifecycle: 'complete')

      error = assert_raises(DevSession::Error) do
        finalize_core(runner, slug, as_is: true)
      end

      assert_includes(error.message, 'feature head is not merged')
      assert_includes(error.message, "#{slug} -> origin/master")
    end
  end

  def test_archive_refuses_an_active_codex_turn_without_quiescing
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-active-turn'
      authority_dir = File.join(workspace, 'runtime-authority')
      tmux = ManagedTmux.new(
        slug,
        workspace:,
        socket_path: '/run/test/tmux.sock',
        codex_thread_id: 'thread-1',
        codex_socket_path: '/run/test/codex.sock',
        codex_client_version: '0.152.1',
        id: '$7'
      )
      runner = DevSession::Runner.new(
        workspace:,
        authority_dir:,
        codex_socket: '/run/test/codex.sock',
        codex_version: '0.152.1',
        tmux:,
        portal_command: [RbConfig.ruby, '-e', "warn 'thread is active'; exit 1"],
        out: StringIO.new,
        err: StringIO.new,
        today: TODAY,
        env: {}
      )
      runner.ensure_tracking_files(slug)
      runner.send(:ensure_portal_manifest, slug)
      runner.start(slug, as_is: true, new: false, attach: false, run_codex: false)
      manifest = runner.send(:ensure_portal_manifest, slug, creation_journal: nil)
      manifest['codex'] = {
        'thread_id' => 'thread-1',
        'socket_path' => '/run/test/codex.sock',
        'client_version' => '0.152.1'
      }
      runner.send(:write_portal_manifest, slug, manifest)
      commit_tracking(workspace, slug, lifecycle: 'complete')

      error = assert_raises(DevSession::CommandError) do
        runner.archive(slug, as_is: true)
      end

      assert_includes(error.message, 'thread is active')
      refute(tmux.quiesced)
      assert(File.directory?(File.join(workspace, 'work', slug)))
      refute(File.exist?(File.join(workspace, 'archive', slug)))
    end
  end

  def test_finalize_accepts_an_unmerged_abandoned_branch
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.worktree_add(
        slug, 'sample', as_is: true, name: nil, branch: nil,
        base: 'master', fetch: false
      )
      path = File.join(workspace, 'worktrees', slug, 'sample')
      configure_git_identity(path)
      File.write(File.join(path, 'discarded.txt'), "discarded feature\n")
      assert_git_success('git', '-C', path, 'add', 'discarded.txt')
      assert_git_success('git', '-C', path, 'commit', '-m', 'discarded feature')
      commit_tracking(workspace, slug, lifecycle: 'abandoned')

      finalize_core(runner, slug, as_is: true)

      assert(File.directory?(File.join(workspace, 'archive', slug)))
    end
  end

  def test_revive_current_archive_clears_terminal_metadata
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.worktree_add(
        slug, 'sample', as_is: true, name: nil, branch: nil,
        base: 'master', fetch: false
      )
      merge_registered_branches(workspace, slug)
      commit_tracking(workspace, slug, lifecycle: 'complete')
      finalize_core(runner, slug, as_is: true)
      commit_archive_move(workspace, slug)
      configure_workspace_origin(workspace)

      journal = runner.send(:prepare_revive_journal!, slug, 'complete')
      runner.send(:finish_revive_tracking!, slug, journal)
      File.unlink(runner.send(:lifecycle_journal_file, slug, 'revive'))

      state = File.read(File.join(workspace, 'work', slug, 'state.md'))
      assert_match(/\A---\nlifecycle: active\n---\n/, state)
      manifest = YAML.safe_load(File.read(File.join(workspace, 'work', slug, 'portal.yml')))
      refute(manifest.key?('finalized_at'))
      refute(manifest.dig('repositories', 0).key?('final_head_sha'))
      refute(manifest.key?('creation'))
      refute(manifest.key?('codex'))
      refute(File.exist?(File.join(workspace, 'archive', slug)))

      runner.worktree_add(
        slug, 'sample', as_is: true, name: nil, branch: nil,
        base: nil, fetch: false
      )
      assert(File.directory?(File.join(workspace, 'worktrees', slug, 'sample')))
    end
  end

  def test_revive_journal_repeats_parent_sync_after_an_interrupted_move
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-interrupted'
      archived_runner(workspace, slug)
      configure_workspace_origin(workspace)
      runtime = File.join(workspace, 'runtime-authority')
      runner = runner_for(workspace, authority_dir: runtime)
      runner.send(:prepare_revive_journal!, slug, 'complete')
      File.rename(
        File.join(workspace, 'archive', slug),
        File.join(workspace, 'work', slug)
      )

      FileUtils.rm_rf(runtime)
      synced = []
      runner_class = Class.new(DevSession::Runner) do
        define_method(:fsync_directory) do |path|
          synced << path
          super(path)
        end
      end
      retry_runner = runner_class.new(
        workspace:,
        authority_dir: runtime,
        tmux: NullTmux.new,
        out: StringIO.new,
        err: StringIO.new,
        today: TODAY,
        env: {}
      )
      journal = retry_runner.send(:load_revive_journal, slug)
      retry_runner.send(:finish_revive_tracking!, slug, journal)

      state = File.read(File.join(workspace, 'work', slug, 'state.md'))
      assert_match(/\A---\nlifecycle: active\n---\n/, state)
      refute(File.exist?(File.join(workspace, 'archive', slug)))
      assert(File.exist?(File.join(workspace, 'worktrees', '.locks', "#{slug}.revive.json")))
      assert_includes(synced, File.join(workspace, 'archive'))
      assert_includes(synced, File.join(workspace, 'work'))
    end
  end

  def test_revive_journal_rejects_a_changed_plan_after_an_interrupted_move
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-interrupted-plan'
      archived_runner(workspace, slug)
      configure_workspace_origin(workspace)
      runner = runner_for(workspace)
      runner.send(:prepare_revive_journal!, slug, 'complete')
      File.rename(
        File.join(workspace, 'archive', slug),
        File.join(workspace, 'work', slug)
      )
      File.write(File.join(workspace, 'work', slug, 'plan.md'), "truncated\n")

      error = assert_raises(DevSession::Error) do
        journal = runner.send(:load_revive_journal, slug)
        runner.send(:finish_revive_tracking!, slug, journal)
      end
      assert_match(/revived plan changed after revive was prepared/, error.message)
      assert(File.exist?(File.join(workspace, 'worktrees', '.locks', "#{slug}.revive.json")))
    end
  end

  def test_revive_with_an_existing_thread_records_exact_recovery_provenance
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-existing-thread'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      manifest = runner.send(:ensure_portal_manifest, slug)
      manifest['codex']['thread_id'] = 'thread-existing'
      manifest['creation']['initial_goal_sent'] = true
      runner.send(:write_portal_manifest, slug, manifest)
      commit_tracking(workspace, slug, lifecycle: 'complete')
      finalize_core(runner, slug, as_is: true)
      commit_archive_move(workspace, slug)
      configure_workspace_origin(workspace)

      journal = runner.send(:prepare_revive_journal!, slug, 'complete')
      runner.send(:finish_revive_tracking!, slug, journal)

      revived = YAML.safe_load(File.read(File.join(workspace, 'work', slug, 'portal.yml')))
      assert_equal('thread-existing', revived.dig('codex', 'thread_id'))
      assert_equal('revived', revived.dig('creation', 'tracking_origin'))
      assert_match(/\A[0-9a-f]{64}\z/, revived.dig('creation', 'tracking_plan_sha256'))
      assert_match(/\A[0-9a-f]{64}\z/, revived.dig('creation', 'tracking_state_sha256'))
    end
  end

  def test_start_revived_existing_thread_restores_frozen_lead_instructions_without_a_goal
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-existing-thread-recovery'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      File.write(File.join(workspace, 'work', slug, 'plan.md'), "# Plán obnovy\n")
      File.write(File.join(workspace, 'work', slug, 'state.md'), "Obnova připravena.\n", mode: 'a')
      manifest = runner.send(:ensure_portal_manifest, slug)
      manifest['codex'] = {
        'thread_id' => 'thread-existing',
        'socket_path' => '/run/current/app-server.sock',
        'client_version' => '0.152.1'
      }
      manifest['creation']['initial_goal_sent'] = true
      runner.send(:write_portal_manifest, slug, manifest)
      commit_tracking(workspace, slug, lifecycle: 'complete')
      finalize_core(runner, slug, as_is: true)
      commit_archive_move(workspace, slug)
      configure_workspace_origin(workspace)
      journal = runner.send(:prepare_revive_journal!, slug, 'complete')
      runner.send(:finish_revive_tracking!, slug, journal)
      File.unlink(runner.send(:lifecycle_journal_file, slug, 'revive'))

      calls = File.join(workspace, 'portal-calls')
      portal = File.join(workspace, 'portal.rb')
      File.write(portal, <<~RUBY)
        require 'json'
        File.open(#{calls.dump}, 'a') { |file| file.puts(ARGV.join(' ')) }
        puts JSON.generate(threadId: 'thread-existing') if ARGV[0, 2] == ['thread', 'create']
      RUBY
      session = DevSession::Tmux::Session.new(
        id: '$revived', name: slug, mark: '1', slug:, workspace:,
        socket_path: '/run/current/tmux.sock', codex_thread_id: 'thread-existing',
        codex_socket_path: '/run/current/app-server.sock',
        codex_client_version: '0.152.1', codex_pane_id: '%1'
      )
      runner_class = Class.new(DevSession::Runner) do
        define_method(:frozen_direct_team_lead_instructions) do |candidate_slug, root_thread_id|
          raise 'wrong restored lead identity' unless candidate_slug == slug && root_thread_id == 'thread-existing'

          'Frozen lead prompt.'
        end
        define_method(:create_tmux_session) { |*_args, **_options| session }
        define_method(:sync_slug) { |*_args, **_options| session }
        define_method(:revalidate_session!) { |_selected| session }
        define_method(:reconcile_native_client!) { |_slug, selected, **_options| selected }
        define_method(:verify_codex_client!) {}
      end
      out = StringIO.new
      starter = runner_class.new(
        workspace:,
        tmux: NullTmux.new,
        codex_socket: '/run/current/app-server.sock',
        codex_version: '0.152.1',
        portal_command: [RbConfig.ruby, portal],
        out:,
        err: StringIO.new,
        today: TODAY,
        env: {}
      )

      starter.start(
        slug,
        as_is: true,
        new: false,
        attach: false,
        run_codex: true,
        json: true,
        exclusive: false
      )

      assert_equal('thread-existing', JSON.parse(out.string).fetch('threadId'))
      recorded = File.read(calls)
      assert_includes(recorded, 'thread create')
      assert_includes(recorded, '--thread-id thread-existing')
      assert_includes(recorded, '--recover-archived')
      assert_includes(recorded, '--lead-instructions Frozen lead prompt.')
      refute_includes(recorded, 'ensure-initial')
      updated = YAML.safe_load(File.read(File.join(workspace, 'work', slug, 'portal.yml')))
      assert_equal('thread-existing', updated.dig('codex', 'thread_id'))
      refute(updated.dig('creation').key?('tracking_origin'))
      refute(updated.dig('creation').key?('tracking_plan_sha256'))
      refute(updated.dig('creation').key?('tracking_state_sha256'))
    end
  end

  def test_revived_thread_recovery_defers_version_refresh_until_authority_is_ready
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      slug = '2026-06-06-existing-thread-retry'
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      manifest = runner.send(:ensure_portal_manifest, slug)
      manifest['codex'] = {
        'thread_id' => 'thread-existing',
        'socket_path' => '/run/current/app-server.sock',
        'client_version' => '0.152.1'
      }
      manifest['creation']['initial_goal_sent'] = true
      runner.send(:write_portal_manifest, slug, manifest)
      commit_tracking(workspace, slug, lifecycle: 'complete')
      finalize_core(runner, slug, as_is: true)
      commit_archive_move(workspace, slug)
      configure_workspace_origin(workspace)
      journal = runner.send(:prepare_revive_journal!, slug, 'complete')
      runner.send(:finish_revive_tracking!, slug, journal)
      File.unlink(runner.send(:lifecycle_journal_file, slug, 'revive'))

      calls = File.join(workspace, 'portal-calls')
      portal = File.join(workspace, 'portal.rb')
      File.write(portal, <<~RUBY)
        require 'json'
        File.open(#{calls.dump}, 'a') { |file| file.puts(ARGV.join(' ')) }
        puts JSON.generate(threadId: 'thread-existing') if ARGV[0, 2] == ['thread', 'create']
      RUBY
      session = DevSession::Tmux::Session.new(
        id: '$revived', name: slug, mark: '1', slug:, workspace:,
        socket_path: '/run/current/tmux.sock', codex_thread_id: 'thread-existing',
        codex_socket_path: '/run/current/app-server.sock',
        codex_client_version: '0.153.4', codex_pane_id: '%1'
      )
      authority_attempts = 0
      runner_class = Class.new(DevSession::Runner) do
        define_method(:create_tmux_session) { |*_args, **_options| session }
        define_method(:write_session_authority) do |*_args, **_options|
          authority_attempts += 1
          if authority_attempts == 1
            raise DevSession::Error, 'simulated authority publication failure'
          end
        end
        define_method(:sync_slug) { |*_args, **_options| session }
        define_method(:revalidate_session!) { |_selected| session }
        define_method(:reconcile_native_client!) { |_slug, selected, **_options| selected }
        define_method(:verify_codex_client!) {}
      end
      out = StringIO.new
      starter = runner_class.new(
        workspace:,
        tmux: NullTmux.new,
        codex_socket: '/run/current/app-server.sock',
        codex_version: '0.153.4',
        portal_command: [RbConfig.ruby, portal],
        out:,
        err: StringIO.new,
        today: TODAY,
        env: {}
      )

      error = assert_raises(DevSession::Error) do
        starter.start(
          slug,
          as_is: true,
          new: false,
          attach: false,
          run_codex: true,
          json: true,
          exclusive: false
        )
      end
      assert_match(/simulated authority publication failure/, error.message)
      interrupted = YAML.safe_load(File.read(File.join(workspace, 'work', slug, 'portal.yml')))
      assert_equal('0.152.1', interrupted.dig('codex', 'client_version'))
      assert_equal('revived', interrupted.dig('creation', 'tracking_origin'))

      starter.start(
        slug,
        as_is: true,
        new: false,
        attach: false,
        run_codex: true,
        json: true,
        exclusive: false
      )

      assert_equal('thread-existing', JSON.parse(out.string).fetch('threadId'))
      assert_equal(2, authority_attempts)
      assert_equal(2, File.readlines(calls).count { |line| line.start_with?('thread create ') })
      recovered = YAML.safe_load(File.read(File.join(workspace, 'work', slug, 'portal.yml')))
      assert_equal('0.153.4', recovered.dig('codex', 'client_version'))
      refute(recovered.dig('creation').key?('tracking_origin'))
      refute(recovered.dig('creation').key?('tracking_plan_sha256'))
      refute(recovered.dig('creation').key?('tracking_state_sha256'))
    end
  end

  def test_accepted_manifestless_revive_keeps_its_journal_and_retained_ref
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      repository = File.join(workspace, 'repos', 'sample.git')
      slug = '2026-06-06-demo'
      assert_git_success('git', "--git-dir=#{repository}", 'branch', slug, 'master')
      master = git_capture_success('git', "--git-dir=#{repository}", 'rev-parse', 'master').strip
      assert_git_success(
        'git', "--git-dir=#{repository}", 'update-ref',
        'refs/remotes/origin/master', master
      )
      assert_git_success(
        'git', "--git-dir=#{repository}", 'symbolic-ref',
        'refs/remotes/origin/HEAD', 'refs/remotes/origin/master'
      )
      tracking = File.join(workspace, 'work', slug)
      FileUtils.mkdir_p(tracking)
      runner = runner_for(workspace)
      File.write(
        File.join(tracking, 'plan.md'),
        <<~PLAN
          # Retained legacy plan

          This substantive plan predates the current tracking template.
        PLAN
      )
      File.write(
        File.join(tracking, 'state.md'),
        <<~STATE
          ---
          lifecycle: active
          ---

          # Retained legacy state

          This substantive state predates the current tracking template.
        STATE
      )
      commit_tracking(workspace, slug, lifecycle: 'complete')
      finalize_core(runner, slug, as_is: true)
      commit_archive_move(workspace, slug)
      configure_workspace_origin(workspace)

      journal = runner.send(:prepare_revive_journal!, slug, 'complete')
      runner.send(:finish_revive_tracking!, slug, journal)
      revived = YAML.safe_load(File.read(File.join(workspace, 'work', slug, 'portal.yml')))
      assert_equal('revived', revived.dig('creation', 'tracking_origin'))
      assert_equal(
        Digest::SHA256.hexdigest(File.read(File.join(workspace, 'work', slug, 'plan.md'))),
        revived.dig('creation', 'tracking_plan_sha256')
      )
      assert_equal(
        Digest::SHA256.hexdigest(File.read(File.join(workspace, 'work', slug, 'state.md'))),
        revived.dig('creation', 'tracking_state_sha256')
      )
      # An already accepted predecessor journal still owns exact recovery.
      # It is not permission to start a new manifestless revive or mutate its slug.
      journal_path = runner.send(:lifecycle_journal_file, slug, 'revive')
      journal_before = File.binread(journal_path)
      plan_before = File.binread(File.join(workspace, 'work', slug, 'plan.md'))
      state_before = File.binread(File.join(workspace, 'work', slug, 'state.md'))
      portal_before = File.binread(File.join(workspace, 'work', slug, 'portal.yml'))
      error = assert_raises(DevSession::Error) do
        runner.worktree_add(slug, 'sample', as_is: true, name: nil, branch: nil, base: nil, fetch: false)
      end
      assert_includes(error.message, 'session revive is unfinished')
      assert_equal(journal_before, File.binread(journal_path))
      assert_equal(plan_before, File.binread(File.join(workspace, 'work', slug, 'plan.md')))
      assert_equal(state_before, File.binread(File.join(workspace, 'work', slug, 'state.md')))
      assert_equal(portal_before, File.binread(File.join(workspace, 'work', slug, 'portal.yml')))
      assert_equal(master, git_capture_success('git', "--git-dir=#{repository}", 'rev-parse', slug).strip)
      refute(File.exist?(File.join(workspace, 'worktrees', slug, 'sample')))
      refute(revived.dig('codex', 'thread_id'))
      assert_empty(revived.fetch('repositories'))
    end
  end

end
