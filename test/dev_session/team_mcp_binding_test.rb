# frozen_string_literal: true

require_relative '../support/dev_session_test_case'
require 'timeout'

class DevSessionTest < Minitest::Test
  class RecordingCapture
    attr_reader :calls

    def initialize
      @calls = []
    end

    def capture(argv, input: nil)
      @calls << [argv, input]
      ['', '', nil]
    end
  end

  class RecordingTeamRunner
    attr_reader :calls

    def initialize
      @calls = []
    end

    def resolve_slug(value, as_is:)
      value
    end

    def team(slug, action:, **options)
      @calls << [slug, action, options]
      ''
    end
  end

  def test_team_parser_leaves_provider_admission_to_scoped_runner
    recorder = RecordingTeamRunner.new
    command = ['team', 'assign', 'member-report', '--as-is', '--to', 'lead',
               '--message-stdin', '--message-id', 'c' * 32]
    cli = DevSession::CLI.new(command, input: StringIO.new('Report'), out: StringIO.new, err: StringIO.new)
    cli.instance_variable_set(:@runner, recorder)
    cli.define_singleton_method(:validate_host_generation!) { raise 'unscoped provider admission' }
    assert_equal(0, cli.run)
    assert_equal('member-report', recorder.calls.fetch(0).fetch(0))
  end

  def test_report_refuses_recreated_slug_with_a_different_lead_thread
    with_workspace do |workspace|
      slug = 'member-report'
      original_root = 'original-lead-thread'
      current_root = 'replacement-lead-thread'
      runner = team_runner(workspace, slug, original_root)
      prepare_team_manifest(runner, slug, current_root)

      error = assert_raises(DevSession::Error) do
        runner.team(slug, action: 'assign', from: 'reviewer0', to: 'lead',
                    message: 'Report text', message_id: 'a' * 32)
      end
      assert_includes(error.message, 'lead thread changed')

      current = team_runner(workspace, slug, current_root)
      assert_equal('', current.team(slug, action: 'assign', from: 'reviewer0', to: 'lead',
                                    message: 'Report text', message_id: 'a' * 32))
    end
  end

  def test_assign_message_uses_stdin_across_both_cli_hops
    with_workspace do |workspace|
      slug = 'member-report'
      runner = team_runner(workspace, slug, 'lead-thread')
      prepare_team_manifest(runner, slug, 'lead-thread')

      capture = RecordingCapture.new
      reporter = team_runner(workspace, slug, 'lead-thread', command_runner: capture)
      assert_equal('', reporter.team(slug, action: 'assign', from: 'reviewer0', to: 'lead',
                                     message: 'Private report text', message_id: 'b' * 32))
      assert_equal(1, capture.calls.length)
      argv, input = capture.calls.fetch(0)
      assert_equal('Private report text', input)
      assert_equal('/dev/stdin', argv.fetch(argv.index('--input-file') + 1))
      assert_equal(File.dirname(File.dirname(File.realpath(RbConfig.ruby))),
                   argv.fetch(argv.index('--package-root') + 1))
      assert_equal('actual-member-thread', argv.fetch(argv.index('--expected-member-thread-id') + 1))
      assert_equal(File.join(workspace, '.xdg-state', 'dev-workspaces', 'profile'),
                   argv.fetch(argv.index('--host-profile') + 1))
      refute_includes(argv.join(' '), 'Private report text')
      refute_includes(argv, '--message')
    end
  end

  def test_message_stdin_is_bounded_and_exclusive_to_assign
    recorder = RecordingTeamRunner.new
    command = ['team', 'assign', 'member-report', '--as-is', '--to', 'lead',
               '--message-stdin', '--message-id', 'c' * 32]
    output = StringIO.new
    errors = StringIO.new
    cli = DevSession::CLI.new(command, input: StringIO.new('Private report text'), out: output, err: errors)
    cli.instance_variable_set(:@runner, recorder)
    assert_equal(0, cli.run)
    assert_equal('Private report text', recorder.calls.fetch(0).fetch(2).fetch(:message))

    conflicting = DevSession::CLI.new(command + ['--message', 'other'], input: StringIO.new('secret'),
                                      out: StringIO.new, err: StringIO.new)
    conflicting.instance_variable_set(:@runner, recorder)
    assert_equal(1, conflicting.run)
    oversized = DevSession::CLI.new(command, input: StringIO.new('x' * (DevSession::MAX_MESSAGE_BYTES + 1)),
                                    out: StringIO.new, err: StringIO.new)
    oversized.instance_variable_set(:@runner, recorder)
    assert_equal(1, oversized.run)
    assert_equal(1, recorder.calls.length)
  end

  def test_paired_cli_only_explains_the_exact_full_team_failures
    with_workspace do |workspace|
      original = File.join(workspace, 'original', 'bin', 'workspace-portal')
      diagnostic = "workspace-portal: Team request returned HTTP 422. Keep the same message ID.\n"
      guidance = 'This Full team uses native IRC. To assign work, mention the member’s @nick in #team.'
      refused = "workspace-portal: Team request returned HTTP 409. Keep the same message ID.\n"
      lost = "workspace-portal: Team request is unconfirmed. Keep the same message ID.\n"
      roster = '{"members":[]}'
      cases = [
        ['snajpagent', 'list', refused, 'Could not read the Team roster (HTTP 409).'],
        ['snajpagent', 'list', lost, 'Could not read the Team roster.'],
        ['snajpagent', 'list', '', nil, {exitstatus: 0, stdout: roster}],
        ['snajpagent', 'list', refused + "additional error\n", nil],
        ['snajpagent', 'list', lost + "additional error\n", nil],
        ['snajpagent', 'list', refused, nil, {stdout: roster}],
        ['snajpagent', 'list', lost, nil, {exitstatus: 75}],
        ['snajpagent', 'list', refused.sub('409', '403'), nil],
        ['pi', 'list', refused, nil],
        ['pi', 'list', lost, nil],
        ['snajpagent', 'assign', diagnostic, guidance],
        ['snajpagent', 'assign', refused, nil],
        ['snajpagent', 'assign', diagnostic + "additional error\n", nil],
        ['snajpagent', 'assign', lost, nil],
        ['snajpagent', 'list', diagnostic, nil],
        ['pi', 'assign', diagnostic, nil]
      ]
      cases.each do |backend, action, stderr, expected, options|
        options ||= {}
        status = Struct.new(:exitstatus).new(options.fetch(:exitstatus, 1))
        stdout = options.fetch(:stdout, '')
        capture = RecordingCapture.new
        capture.define_singleton_method(:capture) do |argv, input: nil|
          calls << [argv, input]
          next [stdout, stderr, status] if status.exitstatus.zero?

          raise DevSession::CommandError.new(argv, status, stdout, stderr)
        end
        runner = DevSession::Runner.new(
          workspace:, tmux: Object.new, command_runner: capture, portal_command: [original],
          codex_socket: File.join(workspace, 'app-server.sock'), authority_dir: File.join(workspace, 'authority'),
          portal_url: 'https://workspace.example', env: { 'XDG_STATE_HOME' => File.join(workspace, '.xdg-state') }
        )
        runner.define_singleton_method(:load_portal_manifest) { |*, **| { 'backend' => { 'kind' => backend } } }
        invoke = -> { runner.team('2026-12-13-team', action:, to: 'implementer0', message: 'Private task', message_id: 'original-id') }
        if status.exitstatus.zero?
          assert_equal(roster, invoke.call)
        else
          error = assert_raises(DevSession::Error, &invoke)
          if expected
            assert_equal(expected, error.message)
          else
            assert_instance_of(DevSession::CommandError, error)
            assert_equal([status, stdout, stderr], [error.status, error.stdout, error.stderr])
          end
        end
        assert_equal(1, capture.calls.length)
        argv, input = capture.calls.first
        assert_equal([original, 'team', action], argv.first(3))
        if action == 'assign'
          assert_equal('Private task', input)
          assert_equal('original-id', argv.fetch(argv.index('--message-id') + 1))
        else
          assert_nil(input)
          refute_includes(argv, '--message-id')
          refute_includes(argv, '--input-file')
        end
        refute_includes(argv, 'Private task')
      end
    end
  end

  def test_assignment_keeps_portal_readers_available_during_native_delivery
    with_workspace do |workspace|
      slug = 'member-report'
      capture = RecordingCapture.new
      runner = team_runner(workspace, slug, 'lead-thread', command_runner: capture)
      prepare_team_manifest(runner, slug, 'lead-thread')
      entered, release = Queue.new, Queue.new
      capture.define_singleton_method(:capture) do |argv, input: nil|
        @calls << [argv, input]
        entered << true
        release.pop
        ['', '', nil]
      end

      File.open(runner.send(:session_lock_file, slug), File::RDWR | File::CREAT, 0o600) do |reader|
        assert(reader.flock(File::LOCK_SH | File::LOCK_NB))
        worker = Thread.new do
          runner.team(slug, action: 'assign', from: 'reviewer0', to: 'lead',
                      message: 'Private report text', message_id: 'd' * 32)
        rescue StandardError => error
          error
        end
        assert(Timeout.timeout(5) { entered.pop }, 'delivery waited for an unrelated portal reader')
        assert_equal(File::LOCK_SH, runner.instance_variable_get(:@held_slug_lock).fetch(:mode))
        File.open(runner.send(:session_lock_file, slug), File::RDWR) do |probe|
          assert(probe.flock(File::LOCK_SH | File::LOCK_NB), 'native delivery excluded portal reads')
          probe.flock(File::LOCK_UN)
          refute(probe.flock(File::LOCK_EX | File::LOCK_NB), 'delivery allowed a lifecycle/provider/goal writer')
        end
        reader.flock(File::LOCK_UN)
        release << true
        assert_equal('', Timeout.timeout(5) { worker.value })
      ensure
        reader.flock(File::LOCK_UN)
        release << true
        assert(worker.join(5), 'assignment did not finish after fixture release') if worker
      end

      assert_equal(1, capture.calls.length)
      argv, input = capture.calls.fetch(0)
      assert_equal('Private report text', input)
      assert_equal('d' * 32, argv.fetch(argv.index('--message-id') + 1))
      assert_equal('/dev/stdin', argv.fetch(argv.index('--input-file') + 1))
    end
  end

  def test_assignment_waits_for_exclusive_access_before_forwarding_exact_message
    with_workspace do |workspace|
      slug = 'member-report'
      capture = RecordingCapture.new
      runner = team_runner(workspace, slug, 'lead-thread', command_runner: capture)
      prepare_team_manifest(runner, slug, 'lead-thread')

      with_waiting_assignment(runner, slug, lock_mode: File::LOCK_EX) do |holder, worker|
        assert_empty(capture.calls)
        holder.flock(File::LOCK_UN)
        assert_equal('', Timeout.timeout(5) { worker.value })
      end
      assert_equal(1, capture.calls.length)
      argv, input = capture.calls.fetch(0)
      assert_equal('Private report text', input)
      assert_equal('d' * 32, argv.fetch(argv.index('--message-id') + 1))
    end
  end

  def test_assignment_rechecks_lifecycle_after_exclusive_access
    with_workspace do |workspace|
      slug = 'member-report'
      capture = RecordingCapture.new
      runner = team_runner(workspace, slug, 'lead-thread', command_runner: capture)
      prepare_team_manifest(runner, slug, 'lead-thread')
      with_waiting_assignment(runner, slug, lock_mode: File::LOCK_EX) do |holder, worker|
        File.write(runner.send(:start_journal_file, slug), '{}', mode: 'w', perm: 0o600)
        holder.flock(File::LOCK_UN)
        error = Timeout.timeout(5) { worker.value }
        assert_instance_of(DevSession::Error, error)
        assert_includes(error.message, 'session start is unfinished')
        assert_empty(capture.calls)
      end
    end
  end

  def test_assignment_rechecks_lead_identity_after_waiting_for_exclusive_access
    with_workspace do |workspace|
      slug = 'member-report'
      capture = RecordingCapture.new
      runner = team_runner(workspace, slug, 'lead-thread', command_runner: capture)
      prepare_team_manifest(runner, slug, 'lead-thread')

      with_waiting_assignment(runner, slug, lock_mode: File::LOCK_EX) do |holder, worker|
        assert_empty(capture.calls)
        prepare_team_manifest(runner, slug, 'replacement-lead-thread')
        holder.flock(File::LOCK_UN)
        error = Timeout.timeout(5) { worker.value }
        assert_instance_of(DevSession::Error, error)
        assert_includes(error.message, 'lead thread changed')
        assert_empty(capture.calls)
      end
    end
  end

  def test_concurrent_assignments_reach_team_admission_without_runtime_exclusion
    with_workspace do |workspace|
      slug = 'member-report'
      capture = RecordingCapture.new
      entered, release = Queue.new, Queue.new
      capture.define_singleton_method(:capture) do |argv, input: nil|
        @calls << [argv, input]
        entered << argv.fetch(argv.index('--message-id') + 1)
        release.pop
        ['', '', nil]
      end
      runners = 2.times.map { team_runner(workspace, slug, 'lead-thread', command_runner: capture) }
      prepare_team_manifest(runners.first, slug, 'lead-thread')
      workers = []
      ids = %w[d e].map { |char| char * 32 }
      runners.each_with_index do |runner, index|
        workers << Thread.new do
          runner.team(slug, action: 'assign', from: 'reviewer0', to: 'lead',
                      message: 'Private report text', message_id: ids[index])
        rescue StandardError => error
          error
        end
      end
      assert_equal(ids.sort, Timeout.timeout(5) { 2.times.map { entered.pop }.sort })
      2.times { release << true }
      workers.each { |worker| assert_equal('', Timeout.timeout(5) { worker.value }) }
      assert_equal(2, capture.calls.length)
      capture.calls.each do |argv, input|
        assert_equal('Private report text', input)
        assert_equal('actual-member-thread', argv.fetch(argv.index('--expected-member-thread-id') + 1))
      end
    ensure
      2.times { release << true } if release
      workers&.each { |worker| assert(worker.join(5), 'concurrent assignment fixture did not settle') }
    end
  end

  def test_add_waits_for_shared_access_before_forwarding_exact_request
    with_workspace do |workspace|
      slug = 'member-add'
      capture = RecordingCapture.new
      runner = team_runner(workspace, slug, 'lead-thread', command_runner: capture, reporter: false)
      prepare_team_manifest(runner, slug, 'lead-thread')
      options = {action: 'add', role: 'implementer', model: 'gpt-5.5', effort: 'high'}.freeze

      with_waiting_team_command(runner, slug, **options) do |holder, worker|
        assert_empty(capture.calls)
        holder.flock(File::LOCK_UN)
        assert_equal('', Timeout.timeout(5) { worker.value })
      end

      assert_equal(1, capture.calls.length)
      argv, input = capture.calls.fetch(0)
      assert_equal(['team', 'add'], argv[3, 2])
      {'--session-slug' => slug, '--root-thread-id' => 'lead-thread',
       '--cwd' => File.join(workspace, 'work', slug), '--role' => options.fetch(:role),
       '--model' => options.fetch(:model), '--effort' => options.fetch(:effort)}.each do |flag, expected|
        assert_equal(expected, argv.fetch(argv.index(flag) + 1))
      end
      assert_nil(input)
    end
  end

  def test_add_refuses_exclusive_access_without_forwarding
    with_workspace do |workspace|
      slug = 'member-add'
      capture = RecordingCapture.new
      runner = team_runner(workspace, slug, 'lead-thread', command_runner: capture, reporter: false)
      prepare_team_manifest(runner, slug, 'lead-thread')

      File.open(runner.send(:session_lock_file, slug), File::RDWR | File::CREAT, 0o600) do |holder|
        holder.flock(File::LOCK_EX)
        error = Timeout.timeout(5) do
          assert_raises(DevSession::SessionBusyError) do
            runner.team(slug, action: 'add', role: 'implementer', model: 'gpt-5.5', effort: 'high')
          end
        end
        assert_includes(error.message, 'another dev-session command is changing')
        assert_empty(capture.calls)
      end
    end
  end

  def test_add_rechecks_identity_creation_and_lifecycle_after_shared_access
    %w[identity creation lifecycle].each do |drift|
      with_workspace do |workspace|
        slug = 'member-add'
        capture = RecordingCapture.new
        runner = team_runner(workspace, slug, 'lead-thread', command_runner: capture, reporter: false)
        prepare_team_manifest(runner, slug, 'lead-thread')

        with_waiting_team_command(runner, slug, action: 'add', role: 'implementer', model: 'gpt-5.5', effort: 'high') do |holder, worker|
          assert_empty(capture.calls)
          expected = case drift
                     when 'identity'
                       prepare_team_manifest(runner, slug, 'replacement-lead-thread')
                       'lead thread changed'
                     when 'creation'
                       manifest = runner.send(:load_portal_manifest, runner.send(:portal_file, slug), required: true)
                       manifest.fetch('creation')['state'] = 'creating'
                       runner.send(:write_portal_manifest, slug, manifest)
                       'session creation is incomplete'
                     when 'lifecycle'
                       File.write(runner.send(:start_journal_file, slug), '{}', mode: 'w', perm: 0o600)
                       'session start is unfinished'
                     end
          holder.flock(File::LOCK_UN)
          error = Timeout.timeout(5) { worker.value }
          assert_instance_of(DevSession::Error, error)
          assert_includes(error.message, expected)
          assert_empty(capture.calls)
        end
      end
    end
  end

  def test_other_team_mutations_still_refuse_shared_access
    with_workspace do |workspace|
      slug = 'member-report'
      capture = RecordingCapture.new
      runner = team_runner(workspace, slug, 'lead-thread', command_runner: capture)
      prepare_team_manifest(runner, slug, 'lead-thread')

      File.open(runner.send(:session_lock_file, slug), File::RDWR | File::CREAT, 0o600) do |holder|
        holder.flock(File::LOCK_SH)
        Timeout.timeout(5) do
          assert_raises(DevSession::SessionBusyError) do
            runner.team(slug, action: 'remove', address: 'reviewer0')
          end
        end
        assert_empty(capture.calls)
      end
    end
  end

  def test_pi_team_uses_registered_portal_without_codex_thread_or_command_lock
    with_workspace do |workspace|
      slug = '2026-11-18-pi-team'
      capture = RecordingCapture.new
      instance = File.join(workspace, 'registered-instance')
      runner = DevSession::Runner.new(workspace:, portal_command: [RbConfig.ruby, '-e', ''],
        codex_socket: File.join(instance, 'app-server.sock'), authority_dir: File.join(instance, 'authority'),
        portal_url: 'https://portal.example', command_runner: capture,
        out: StringIO.new, err: StringIO.new, env: {'XDG_STATE_HOME' => File.join(workspace, '.xdg-state')})
      runner.ensure_tracking_files(slug)
      manifest = {'schema' => 4, 'slug' => slug,
        'backend' => {'kind' => 'pi', 'contract' => 1, 'session_incarnation' => 'a' * 64},
        'creation' => {'state' => 'creating', 'goal_sha256' => 'b' * 64, 'initial_goal_sent' => false},
        'repositories' => []}
      runner.send(:write_portal_manifest, slug, manifest)
      runner.define_singleton_method(:with_slug_lock) { |_slug, &_block| raise 'Codex command lock entered' }
      assert_equal('', runner.team(slug, action: 'assign', from: 'lead', to: 'reviewer0', message: 'Private task', message_id: 'a' * 32))
      argv, input = capture.calls.fetch(0)
      assert_equal('Private task', input)
      assert_equal(File.join(instance, 'portal.sock'), argv.fetch(argv.index('--portal-socket') + 1))
      refute_includes(argv, '--root-thread-id')
      refute_includes(argv.join(' '), 'Private task')
      assert_raises(DevSession::Error) { runner.team(slug, action: 'assign', to: 'reviewer0', message: 'Task', message_id: 'a' * 32, model: 'ignored') }
      assert_equal(1, capture.calls.length)
      assert_equal('', runner.team(slug, action: 'remove', address: 'reviewer0'))
      remove, input = capture.calls.fetch(1)
      assert_includes(remove, 'remove')
      assert_equal('reviewer0', remove.fetch(remove.index('--address') + 1))
      assert_equal(File.join(instance, 'portal.sock'), remove.fetch(remove.index('--portal-socket') + 1))
      refute_includes(remove, '--root-thread-id')
      assert_nil(input)
      assert_raises(DevSession::Error) { runner.team(slug, action: 'remove', address: 'reviewer0', model: 'ignored') }
      assert_equal(2, capture.calls.length)
    end
  end

  def test_pi_fork_uses_serving_portal_selected_member_without_legacy_locks
    with_workspace do |workspace|
      root = File.join(workspace, '.test-user-state')
      instance = File.join(workspace, 'registered-instance')
      capture = RecordingCapture.new
      tmux = Object.new
      tmux.define_singleton_method(:managed_session_identities) { [] }
      runner = DevSession::Runner.new(workspace:, tmux:, portal_command: [RbConfig.ruby, '-e', ''],
        codex_socket: File.join(instance, 'app-server.sock'), authority_dir: File.join(instance, 'authority'),
        portal_url: 'https://portal.example', command_runner: capture, out: StringIO.new, err: StringIO.new,
        env: {'DEV_WORKSPACES_STATE' => root})
      slug = '2026-11-18-pi-source'
      runner.ensure_tracking_files(slug)
      directory = WorkspaceSessionBackends.binding_directory(root, workspace)
      FileUtils.mkdir_p(directory, mode: 0700)
      binding = {'schema' => 1, 'backend' => 'pi', 'backend_contract' => 1, 'workspace' => workspace, 'slug' => slug,
        'session_incarnation' => 'a' * 64, 'creation_receipt_id' => 'b' * 64, 'revision' => 2, 'state' => 'ready',
        'conversations' => [{'address' => 'lead', 'incarnation' => 'c' * 64, 'state' => 'ready', 'native_id' => 'native-lead'},
          {'address' => 'reviewer0', 'incarnation' => 'd' * 64, 'state' => 'ready', 'native_id' => 'native-reviewer'}]}
      File.write(File.join(directory, "#{slug}.json"), JSON.generate(binding), mode: 'w', perm: 0600)
      runner.define_singleton_method(:with_creation_lock) { |*| raise 'legacy creation entered' }
      runner.fork(slug, '2026-11-18-pi-fork', as_is: true, json: true, member: 'reviewer0')
      argv, = capture.calls.fetch(0)
      assert_includes(argv, 'fork')
      assert_equal('reviewer0', argv.fetch(argv.index('--member') + 1))
      assert_equal(File.join(instance, 'portal.sock'), argv.fetch(argv.index('--portal-socket') + 1))
      %w[--model --effort --provider --goal-file --root-thread-id].each { |key| refute_includes(argv, key) }
      assert_raises(DevSession::Error) { runner.fork(slug, '2026-11-18-pi-fork', as_is: true, json: true, model: 'ignored') }
      assert_equal(1, capture.calls.length)
      # A backend-record error is not a source lookup failure and must never
      # enter legacy destination locks or select the Codex path.
      File.write(File.join(directory, "#{slug}.json"), '{}', mode: 'w', perm: 0600)
      assert_raises(WorkspaceSessionBackends::Error) do
        runner.fork(slug, '2026-11-18-pi-fork', as_is: true, json: true, member: 'reviewer0')
      end
      assert_equal(1, capture.calls.length)
    end
  end

  private

  def with_waiting_assignment(runner, slug, lock_mode: File::LOCK_SH)
    with_waiting_team_command(runner, slug, lock_mode:, action: 'assign', from: 'reviewer0', to: 'lead',
                              message: 'Private report text', message_id: 'd' * 32) do |holder, worker|
      yield holder, worker
    end
  end

  def with_waiting_team_command(runner, slug, lock_mode: File::LOCK_SH, **options)
    waiting = Queue.new
    runner.define_singleton_method(:lifecycle_access_waiting) { |value| waiting << value }
    File.open(runner.send(:session_lock_file, slug), File::RDWR | File::CREAT, 0o600) do |holder|
      holder.flock(lock_mode)
      File.open(runner.send(:session_lock_file, slug), File::RDWR) do |probe|
        refute(probe.flock(File::LOCK_EX | File::LOCK_NB), 'owner did not exclude the initial exclusive attempt')
      end
      worker = Thread.new do
        runner.team(slug, **options)
      rescue StandardError => error
        error
      end
      assert_equal(slug, Timeout.timeout(5) { waiting.pop })
      current = File.stat(runner.send(:session_lock_file, slug))
      assert_equal([holder.stat.dev, holder.stat.ino], [current.dev, current.ino])
      yield holder, worker
    ensure
      holder.flock(File::LOCK_UN)
      assert(worker.join(5), 'team command did not finish after shared access was released') if worker
    end
  end

  def team_runner(workspace, slug, expected_root, command_runner: nil, reporter: true)
    DevSession::Runner.new(workspace:, tmux: Object.new, portal_command: [RbConfig.ruby, '-e', ''],
                           command_runner:, out: StringIO.new, err: StringIO.new, env: {
      'XDG_STATE_HOME' => File.join(workspace, '.xdg-state'),
      DevSession::ENV_SLUG => slug,
      DevSession::ENV_EXPECTED_ROOT_THREAD_ID => expected_root,
      **(reporter ? {DevSession::ENV_MEMBER_ADDRESS => 'reviewer0',
                     DevSession::ENV_EXPECTED_MEMBER_THREAD_ID => 'actual-member-thread'} : {})
    })
  end

  def prepare_team_manifest(runner, slug, root_thread)
    runner.ensure_tracking_files(slug)
    manifest = runner.send(:new_portal_manifest, slug)
    manifest['codex']['thread_id'] = root_thread
    runner.send(:write_portal_manifest, slug, manifest)
  end
end
