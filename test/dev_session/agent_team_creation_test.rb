# frozen_string_literal: true

require_relative '../support/dev_session_test_case'

class DevSessionTest < Minitest::Test
  def test_goal_policy_preparation_forwards_frozen_creation_settings
    with_workspace do |workspace|
      runner = DevSession::Runner.new(workspace:, authority_dir: File.join(workspace, 'authority'),
        codex_socket: '/run/test/codex.sock', codex_version: '0.174.0',
        portal_command: ['fixture-portal'], env: {'XDG_STATE_HOME' => File.join(workspace, '.state')},
        out: StringIO.new, err: StringIO.new)
      captured = []
      runner.define_singleton_method(:creation_capture) do |argv, env:, pass_fds:|
        raise 'creation owner descriptor lost' unless pass_fds.length == 1 &&
          env['DEV_SESSION_LIFECYCLE_LOCK_FD'] == pass_fds.first.fileno.to_s
        captured << argv
        ''
      end
      runner.send(:with_slug_lock, 'destination') do
        [nil, 'saved-provider'].each do |provider|
          runner.send(:prepare_portal_goal_policy!, 'destination', 'saved-root', nil,
            model: 'saved-model', effort: 'high', provider:)
        end
      end
      captured.each do |argv|
        assert_equal(['fixture-portal', 'thread', 'prepare-goal-policy'], argv.first(3))
        assert_equal('saved-root', argv.fetch(argv.index('--thread-id') + 1))
        assert_equal('saved-model', argv.fetch(argv.index('--model') + 1))
        assert_equal('high', argv.fetch(argv.index('--effort') + 1))
        assert_includes(argv, '--require-runtime')
      end
      refute_includes(captured.first, '--provider')
      assert_equal('saved-provider', captured.last.fetch(captured.last.index('--provider') + 1))
    end
  end

  def test_creation_journal_writer_rejects_oversize_before_publication
    with_workspace do |workspace|
      runner = DevSession::Runner.new(workspace:, out: StringIO.new, err: StringIO.new)
      preset = direct_team_preset
      preset['leadInstructions'] = 'Coordinate.'
      preset['members'] = 16.times.map do |index|
        {'role' => 'implementer', 'address' => "implementer#{index}",
         'model' => 'model-1', 'reasoningEffort' => 'high',
         'behavior' => 'implementer', 'purpose' => 'implementation',
         'access' => 'workspace_write', 'instructions' => 'x' * 4096}
      end
      preset['roles'] = ['lead'] + preset['members'].map { |m| m['address'] }
      journal = {'schema' => 3, 'slug' => 'example', 'goal_sha256' => 'c' * 64,
                 'run_codex' => true, 'state' => 'creating', 'tmux_identity' => 'd' * 64,
                 'model' => preset['leadModel'], 'effort' => preset['leadEffort'], 'direct_team' => preset}
      path = File.join(workspace, 'example.creation.json')
      assert(runner.send(:valid_direct_team_preset?, preset))
      assert_raises(DevSession::Error) { runner.send(:write_creation_journal, path, journal, create: true) }
      refute(File.exist?(path))
      assert_empty(Dir.glob("#{path}.*.tmp"))
      # Trim only instruction bytes to hit the inclusive persisted-file boundary.
      excess = JSON.generate(journal).bytesize + 1 - 64 * 1024
      preset['members'].each do |member|
        amount = [excess, member['instructions'].bytesize - 1].min
        member['instructions'] = member['instructions'][0, member['instructions'].bytesize - amount]
        excess -= amount
        break if excess.zero?
      end
      runner.send(:write_creation_journal, path, journal, create: true)
      assert_equal(64 * 1024, File.size(path))
      assert_equal(journal, runner.send(:read_private_json_object, path, 'creation journal', max_size: 64 * 1024, mode: 0o600))
      # A newline that takes the record over the limit must preserve the old file.
      preset['members'][0]['instructions'] += 'x'
      assert_raises(DevSession::Error) { runner.send(:write_creation_journal, path, journal, create: false) }
      assert_equal(64 * 1024, File.size(path))
    end
  end

  def test_repeated_direct_member_addresses_are_contiguous
    with_workspace do |workspace|
      runner = DevSession::Runner.new(workspace:, out: StringIO.new, err: StringIO.new)
      preset = direct_team_preset
      second = preset['members'].last.merge('address' => 'implementer1')
      preset['members'] << second
      preset['roles'] << 'implementer1'
      assert(runner.send(:valid_direct_team_preset?, preset))
      %w[implementer0 implementer2 implementer01].each do |address|
        second['address'] = preset['roles'][-1] = address
        refute(runner.send(:valid_direct_team_preset?, preset), address)
      end
    end
  end

  def test_direct_creation_browser_notification_preference_is_optional_boolean
    with_workspace do |workspace|
      runner = DevSession::Runner.new(workspace:, out: StringIO.new, err: StringIO.new)
      preset = direct_team_preset
      current = {
        'schema' => 3, 'workspace' => workspace, 'receiptId' => 'c' * 64,
        'deletionHistorySha256' => 'd' * 64, 'attempt' => 1,
        'validated' => true, 'state' => 'running', 'phase' => 'initializing',
        'startedAt' => '2026-10-14T12:00:00Z', 'updatedAt' => '2026-10-14T12:00:00Z',
        'directTeam' => preset, 'model' => preset.fetch('leadModel'),
        'effort' => preset.fetch('leadEffort'),
        'request' => {'kind' => 'new', 'slug' => 'example', 'goal' => 'Work',
                      'team' => preset.fetch('id'), 'catalogDigest' => preset.fetch('catalogDigest')}
      }
      validate = lambda do
        runner.send(:validate_current_direct_portal_receipt!, current,
                    {'receipt_id' => 'c' * 64}, 'example',
                    model: preset.fetch('leadModel'), effort: preset.fetch('leadEffort'), direct_team: preset)
      end
      validate.call
      [true, false].each do |value|
        current['request']['browserNotificationsEnabled'] = value
        validate.call
      end
      [nil, 0, 'false', [], {}].each do |value|
        current['request']['browserNotificationsEnabled'] = value
        assert_raises(DevSession::Error) { validate.call }
      end
      current['request'].delete('browserNotificationsEnabled')
      current['request']['destinationSettings'] = true
      assert_raises(DevSession::Error) { validate.call } # Plan-only field.
      current['request'].merge!(
        'kind' => 'plan', 'source' => 'source', 'sourceThreadId' => 'source-thread',
        'sourceIdentity' => 'e' * 64, 'planTurnId' => 'plan-turn', 'planSha256' => 'f' * 64
      )
      current['request'].delete('goal')
      [true, false].each do |value|
        current['request']['destinationSettings'] = value
        validate.call
      end
      [nil, 0, 'true', [], {}].each do |value|
        current['request']['destinationSettings'] = value
        assert_raises(DevSession::Error) { validate.call }
      end
    end
  end

  def test_portal_direct_creation_preserves_provider_through_initialization_and_retry
    [nil, 'openai', 'pool', :inherited_daybreak, :inherited_blue].each do |choice|
      inherited_daybreak = %i[inherited_daybreak inherited_blue].include?(choice)
      provider = inherited_daybreak ? nil : choice
      with_workspace do |workspace|
        slug = '2026-09-22-portal-provider'
        preset = recovery_direct_team_preset
        if choice == :inherited_blue
          preset['leadModel'] = 'gpt-6.1-sol'
          preset.fetch('members').each do |member|
            member['model'] = member['role'] == 'architect' ? 'gpt-6-astra' : 'gpt-6.1-sol'
          end
        end
        # Large saved instructions exercise retry against a full team snapshot.
        2.times do |i|
          member = preset.fetch('members').last.merge('address' => "implementer#{i + 1}")
          preset.fetch('members') << member
          preset.fetch('roles') << member.fetch('address')
        end
        preset.fetch('members').each { |member| member['instructions'] = 'x' * 4096 }
        scenario = DirectCreationScenario.new
        runner = direct_creation_runner(workspace, scenario, runner_class: LostRootDirectCreationRunner)
        selections = []
        # Provider host effects and native threads are external to this Ruby
        # initialization test; receipt, binding, journal and retry are real.
        runner.define_singleton_method(:prepare_provider_selection!) do |_slug, journal, selected|
          selections << selected
          raise 'provider lost before binding' unless journal['provider'] == provider && selected == provider
        end
        runner.define_singleton_method(:validate_retained_provider_selection!) do |_slug, _manifest, selected|
          raise 'provider changed on retry' unless selected == provider
        end
        directory = File.join(workspace, '.portal-private')
        FileUtils.mkdir_p(directory, mode: 0o700)
        preset_path = File.join(workspace, 'preset.json')
        File.write(preset_path, JSON.generate(preset))
        File.chmod(0o600, preset_path)
        id = 'c' * 64
        current = {
          'schema' => 3, 'workspace' => workspace, 'receiptId' => id,
          'deletionHistorySha256' => Digest::SHA256.hexdigest(''), 'attempt' => 1,
          'validated' => true, 'state' => 'failed', 'phase' => 'Initialization stopped',
          'startedAt' => '2026-10-14T12:00:00Z', 'updatedAt' => '2026-10-14T12:00:00Z',
          'error' => 'initialize session: direct team creation request is no longer current',
          'directTeam' => preset, 'model' => preset.fetch('leadModel'), 'effort' => preset.fetch('leadEffort'),
          'request' => {'kind' => 'new', 'slug' => slug, 'goal' => 'Work',
                        'team' => preset.fetch('id'), 'catalogDigest' => preset.fetch('catalogDigest'),
                        'browserNotificationsEnabled' => false}
        }
        daybreak = provider == 'pool' || inherited_daybreak
        current['request']['daybreak'] = true if daybreak
        current['request']['provider'] = provider if provider
        path = File.join(directory, "#{slug}.json")
        File.write(path, JSON.generate(current))
        File.chmod(0o600, path)
        options = {as_is: true, new: false, attach: false, run_codex: true,
                   goal_text: 'Work', daybreak:, json: true, exclusive: true, team_preset: preset_path,
                   model: preset.fetch('leadModel'), effort: preset.fetch('leadEffort'), provider:,
                   creation_receipt_id: id, creation_evidence: File.join(directory, "#{slug}.#{id}.complete.json")}
        if inherited_daybreak
          state_root = File.join(workspace, '.xdg-state', 'dev-workspaces')
          preparation_dir = File.join(state_root, 'portal', "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}")
          pending = File.join(preparation_dir, 'session-preparations')
          creations = File.join(preparation_dir, 'creations')
          FileUtils.mkdir_p([pending, creations], mode: 0o700)
          FileUtils.cp(path, creations, preserve: true)
          preparation_id = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
          preparation = {
            'schema' => 1, 'inputVersion' => 1, 'workspace' => workspace, 'requestId' => preparation_id,
            'receiptId' => id, 'inputDigest' => 'a' * 64, 'state' => 'handed_off', 'slug' => slug,
            'epoch' => current.fetch('deletionHistorySha256'), 'handoff' => current.fetch('request'),
            'snapshot' => {
              'input' => {'daybreak' => true, 'daybreakPreset' => choice == :inherited_blue ? 'blue-v2' : 'model-lead'},
              'preset' => preset
            }
          }
          File.write(File.join(pending, "#{preparation_id}.json"), JSON.generate(preparation), perm: 0o600)
          runner.instance_variable_set(:@workspace_state_root, state_root)
          runner.instance_variable_get(:@env).merge!('DEV_WORKSPACES_STATE' => state_root, 'DEV_WORKSPACE_NAME' => 'demo')
          lock_path = File.join(state_root, 'providers', 'demo', 'creation-admission.lock')
          status = {'active' => 'pool', 'providers' => [{'id' => 'openai', 'kind' => 'subscription'}]}
          capture = runner.instance_variable_get(:@command_runner)
          original_capture = capture.method(:capture)
          capture.define_singleton_method(:capture) do |argv, **keywords|
            next original_capture.call(argv, **keywords) unless argv.drop(1) == %w[provider status demo]

            File.open(lock_path, File::RDWR) do |file|
              raise 'creation admission was released before the provider check' if file.flock(File::LOCK_EX | File::LOCK_NB)
            end
            [JSON.generate(status), '', nil]
          end
          journal_path = runner.send(:creation_journal_file, slug)
          error = assert_raises(DevSession::Error) { runner.start(slug, **options) }
          assert_includes(error.message, 'inherited Daybreak preparation does not match')
          options[:required_provider] = 'openai'
          error = assert_raises(DevSession::Error) { runner.start(slug, **options) }
          assert_includes(error.message, 'workspace default must be Codex subscription')
          refute(File.exist?(journal_path))
          assert_empty(scenario.events)

          status['active'] = 'openai'
          status['operation'] = {'phase' => 'applying'}
          error = assert_raises(DevSession::Error) { runner.start(slug, **options) }
          assert_includes(error.message, 'provider transition is reserved')
          refute(File.exist?(journal_path))
          status.delete('operation')
          scenario.lose_root_response = true
          error = assert_raises(DevSession::Error) { runner.start(slug, **options) }
          assert_includes(error.message, 'successful root helper JSON was lost')
          journal = File.binread(journal_path)
          status['active'] = 'pool'
          error = assert_raises(DevSession::Error) { runner.start(slug, **options) }
          assert_includes(error.message, 'workspace default must be Codex subscription')
          assert_equal(journal, File.binread(journal_path))
          assert_equal(0, scenario.turn_starts)
          status['active'] = 'openai'
          selections.clear
        end
        scenario.queue_send(:success)
        runner.start(slug, **options)
        status['active'] = 'pool' if inherited_daybreak
        runner.start(slug, **options)
        assert_equal(1, scenario.events.count(:root_created))
        assert_equal(1, scenario.turn_starts)
        assert_equal(1, scenario.applied_presets.length)
        journal = JSON.parse(File.read(runner.send(:creation_journal_file, slug)))
        assert_equal('ready', journal.fetch('state'))
        assert_equal(daybreak, journal.fetch('daybreak', false))
        assert_equal(daybreak, scenario.root_daybreak)
        assert_equal(daybreak, scenario.team_daybreak)
        assert_raises(DevSession::Error) { runner.start(slug, **options.merge(daybreak: !daybreak)) }
        provider ? assert_equal(provider, journal['provider']) : assert_nil(journal['provider'])
        assert_equal([provider], selections)
        [nil, 'openai', 'pool'].reject { |value| value == provider || inherited_daybreak }.each do |changed|
          error = assert_raises(DevSession::Error) { runner.start(slug, **options.merge(provider: changed)) }
          assert_includes(error.message, 'provider does not match the accepted request')
        end
        assert_equal(1, scenario.turn_starts)
      end
    end
  end

  # This file must remain runnable by itself. The aggregate suite happens to
  # define a richer NullTmux later, but this focused journal test only needs
  # the absence of a live session.
  class InertTmux
    def session(_slug)
      nil
    end

    def argv(*arguments)
      ['tmux', *arguments]
    end
  end

  # Keep the publication/first-turn boundary independent from the aggregate
  # suite's tmux fixtures. The runner below exercises the real creation
  # journal and manifest ordering while this small command double models the
  # two durable outcomes exposed by `thread ensure-initial`: a materialized
  # matching initial request reconciles; an unmaterialized or different one
  # must not start another turn.
  class ManagedCreationScenario
    attr_accessor :crash_after_attempt_persistence, :materialized_goal,
                  :session
    attr_reader :ensure_commands, :events, :publication_requests, :turn_starts

    def initialize
      @ensure_commands = []
      @events = []
      @publication_requests = []
      @publication_outcomes = []
      @send_outcomes = []
      @turn_starts = 0
      @published = false
      @crashed_after_attempt_persistence = false
    end

    def queue_publication(*outcomes)
      @publication_outcomes.concat(outcomes)
    end

    def queue_send(*outcomes)
      @send_outcomes.concat(outcomes)
    end

    def publication_response(argv, input)
      request = JSON.parse(input)
      @publication_requests << request
      @events << :publication
      @published = true
      case @publication_outcomes.shift || :success
      when :success
        [JSON.generate(
          'schema' => 1,
          'state_revision' => 1,
          'identity' => {
            'workspace' => argv.fetch(argv.index('--workspace') + 1),
            'slug' => argv.fetch(argv.index('--slug') + 1),
            'root_thread_id' => request.fetch('root_thread_id'),
            'creation_identity' => request.fetch('creation_identity')
          }
        ), '', nil]
      when :response_lost
        raise DevSession::Error, 'managed publication response was lost'
      else
        raise "unknown publication outcome"
      end
    end

    def ensure_initial_response(argv)
      @ensure_commands << argv
      @events << :ensure_initial
      goal = File.read(argv.fetch(argv.index('--input-file') + 1))
      start_unmaterialized = argv.include?('--start-unmaterialized')

      if @materialized_goal
        unless @materialized_goal == goal
          raise DevSession::Error, 'materialized Codex thread has a different initial goal'
        end

        return ['', '', nil]
      end

      unless start_unmaterialized
        raise DevSession::Error,
              'initial request may already have been accepted by the unmaterialized Codex thread'
      end

      @turn_starts += 1
      case @send_outcomes.shift || :success
      when :success
        @materialized_goal = goal
        ['', '', nil]
      when :response_lost_unmaterialized
        raise DevSession::Error, 'initial turn response was lost'
      when :response_lost_materialized_exact
        @materialized_goal = goal
        raise DevSession::Error, 'initial turn response was lost after materialization'
      when :response_lost_materialized_different
        @materialized_goal = "different initial goal\n"
        raise DevSession::Error, 'initial turn response was lost after materialization'
      else
        raise 'unknown initial-turn outcome'
      end
    end

    def published?
      @published
    end

    def record_attempt_persistence!
      @events << :attempt_persisted
      return unless crash_after_attempt_persistence && !@crashed_after_attempt_persistence

      @crashed_after_attempt_persistence = true
      raise DevSession::Error, 'crash after managed publication before attempt persistence'
    end
  end

  class ManagedCreationCommandRunner
    def initialize(scenario)
      @scenario = scenario
    end

    def capture(argv, input: nil, **_options)
      case argv[1, 2]
      when ['agent-teams', 'publish-creation']
        @scenario.publication_response(argv, input)
      when ['thread', 'ensure-initial']
        @scenario.ensure_initial_response(argv)
      else
        raise "unexpected managed-creation command: #{argv.inspect}"
      end
    end
  end

  # The direct creation boundary calls the real roster helper before it asks
  # the lead thread to materialize its first turn. This small App Server
  # double makes that ordering and recovery contract observable without
  # simulating the runtime implementation itself.
  class DirectCreationScenario < ManagedCreationScenario
    attr_accessor :catalog_preset, :lose_root_response
    attr_reader :applied_presets, :member_threads, :root_settings, :root_daybreak, :team_daybreak

    def initialize
      super
      @applied_presets = []
      @member_threads = {}
    end

    def root_created!(model, effort)
      @events << :root_created
      @root_settings = [model, effort]
    end

    def root_thread_response(argv)
      @root_daybreak = argv.include?('--daybreak')
      model = argv.fetch(argv.index('--model') + 1)
      effort = argv.fetch(argv.index('--effort') + 1)
      instructions = argv.fetch(argv.index('--lead-instructions') + 1)
      if @root_settings
        raise 'lost root retry skipped recovery' unless argv.include?('--recover-creating')
        raise 'lost root retry changed frozen settings' unless @root_settings == [model, effort]
        raise 'lost root retry changed frozen instructions' unless @root_instructions == instructions

        @events << :root_adopted
      else
        raise 'fresh root unexpectedly used recovery' if argv.include?('--recover-creating')

        root_created!(model, effort)
        @root_instructions = instructions
        raise DevSession::Error, 'successful root helper JSON was lost' if lose_root_response
      end
      [JSON.generate('threadId' => 'thread-direct'), '', nil]
    end

    def apply_preset_response(argv)
      @team_daybreak = argv.include?('--daybreak')
      preset = JSON.parse(File.read(argv.fetch(argv.index('--preset-file') + 1)))
      @applied_presets << preset
      preset.fetch('members').each do |member|
        address = member.fetch('address')
        settings = [member.fetch('model'), member.fetch('reasoningEffort')]
        existing = @member_threads[address]
        if existing && existing != settings
          raise DevSession::Error, "direct retry changed #{address} settings"
        end
        @member_threads[address] ||= settings
      end
      @events << :members_ready
      [JSON.generate(
        'slug' => argv.fetch(argv.index('--session-slug') + 1),
        'rootThreadId' => argv.fetch(argv.index('--root-thread-id') + 1)
      ), '', nil]
    end

    def ensure_initial_response(argv)
      raise DevSession::Error, 'lead initial turn preceded direct member creation' unless @events.include?(:members_ready)

      super
    end
  end

  class DirectCreationCommandRunner
    attr_reader :commands

    def initialize(scenario)
      @scenario = scenario
      @commands = []
    end

    def capture(argv, input: nil, **_options)
      @commands << argv
      if argv[1] == 'team-preset'
        [JSON.generate(@scenario.catalog_preset), '', nil]
      elsif argv[1, 2] == ['thread', 'create']
        @scenario.root_thread_response(argv)
      elsif argv[1, 2] == ['team', 'apply-preset']
        @scenario.apply_preset_response(argv)
      elsif argv[1, 2] == ['thread', 'ensure-initial']
        @scenario.ensure_initial_response(argv)
      else
        raise "unexpected direct-creation command: #{argv.inspect}"
      end
    end
  end

  class ThreadCommandRunner
    attr_accessor :roster
    attr_reader :commands

    def initialize
      @commands = []
    end

    def capture(argv, **_options)
      @commands << argv
      return [JSON.generate('roster' => roster, 'presets' => []), '', nil] if argv[1, 2] == ['team', 'list']

      [JSON.generate('threadId' => 'thread-frozen'), '', nil]
    end
  end

  class ManagedCreationRunner < DevSession::Runner
    def initialize(*arguments, scenario:, **keywords)
      @scenario = scenario
      super(*arguments, **keywords)
    end

    private

    def select_tmux_for_slug!(_slug); end

    def cleanup_session(_slug)
      @scenario.session
    end

    def create_portal_thread(_slug, persisted_thread_id: nil, **_keywords)
      persisted_thread_id || 'thread-managed'
    end

    def name_portal_thread(_slug, _thread_id); end

    def verify_codex_client!; end

    def create_tmux_session(slug, run_codex:, thread_id:, launch_codex:, identity_token:)
      raise 'managed initial turn launched before persistence' if launch_codex
      raise 'managed initial thread was not created' unless run_codex && thread_id == 'thread-managed'

      @scenario.session ||= DevSession::Tmux::Session.new(
        id: '$8', name: slug, mark: '1', slug:, workspace:,
        environment_slug: slug, socket_path: '/run/test/tmux.sock',
        codex_thread_id: thread_id, codex_socket_path: '/run/test/codex.sock',
        codex_client_version: '0.152.1',
        identity_token:
      )
    end

    def sync_slug(_slug, require_session:, session:)
      raise 'managed tmux session was not supplied' unless require_session && session

      session
    end

    def revalidate_session!(session)
      session
    end

    def ensure_managed_session!(_slug, session:)
      session
    end

    def quiesce_native_client!(_slug, session)
      session
    end

    def reconcile_native_client!(_slug, session, **_keywords)
      session
    end

    def write_portal_manifest(slug, manifest)
      @scenario.record_attempt_persistence! if manifest.dig('creation', 'initial_goal_attempted')
      super
    end
  end

  class DirectCreationRunner < ManagedCreationRunner
    private

    def create_portal_thread(_slug, persisted_thread_id: nil, model:, effort:, **_keywords)
      @scenario.root_created!(model, effort)
      persisted_thread_id || 'thread-direct'
    end

    def create_tmux_session(slug, run_codex:, thread_id:, launch_codex:, identity_token:)
      raise 'direct lead turn launched before member creation' if launch_codex
      raise 'direct root thread was not created' unless run_codex && thread_id == 'thread-direct'

      @scenario.session ||= DevSession::Tmux::Session.new(
        id: '$9', name: slug, mark: '1', slug:, workspace:,
        environment_slug: slug, socket_path: '/run/test/tmux.sock',
        codex_thread_id: thread_id, codex_socket_path: '/run/test/codex.sock',
        codex_client_version: '0.152.1', identity_token:
      )
    end
  end

  def test_ready_managed_creation_journal_is_available_for_an_ordinary_restart
    with_workspace do |workspace|
      runner = managed_runner_for(workspace)
      slug = '2026-09-22-managed'
      path = runner.send(:creation_journal_file, slug)
      File.write(path, JSON.generate(managed_creation_journal(slug, state: 'ready')))
      File.chmod(0o600, path)

      assert_nil(runner.send(:recover_managed_creation!, slug, nil))
    end
  end

  def test_managed_creation_journal_rejects_duplicate_authority_keys
    with_workspace do |workspace|
      runner = managed_runner_for(workspace)
      slug = '2026-09-22-managed'
      path = runner.send(:creation_journal_file, slug)
      payload = JSON.generate(managed_creation_journal(slug, state: 'ready'))
      payload = payload.sub('{', '{"schema":2,')
      File.write(path, payload)
      File.chmod(0o600, path)

      assert_raises(DevSession::Error) { runner.send(:recover_managed_creation!, slug, nil) }
    end
  end

  def test_retired_virtual_team_binding_cannot_start_a_session
    with_workspace do |workspace|
      runner = managed_runner_for(workspace)
      error = assert_raises(DevSession::Error) do
        runner.start(
          '2026-09-22-retired-team', as_is: true, new: false, attach: false,
          run_codex: true, goal_text: 'Use independent team threads.', json: true,
          team_binding: "v1.eyJ4IjoieSJ9.#{'b' * 64}"
        )
      end
      assert_match(/virtual team creation is retired/, error.message)
    end
  end

  def test_direct_creation_builds_immutable_members_before_the_lead_goal_and_retries_without_duplicates
    with_workspace do |workspace|
      slug = '2026-09-22-direct-team'
      goal = File.join(workspace, 'direct-goal.txt')
      File.write(goal, "Start the independent team.\n")
      preset = direct_team_preset
      preset_path = File.join(workspace, 'direct-team.json')
      File.write(preset_path, JSON.generate(preset))
      File.chmod(0o600, preset_path)
      scenario = DirectCreationScenario.new
      scenario.queue_send(:response_lost_materialized_exact)
      runner = direct_creation_runner(workspace, scenario)

      assert_raises(DevSession::Error) { start_direct_creation(runner, slug, goal, preset_path) }
      retry_runner = direct_creation_runner(workspace, scenario)
      start_direct_creation(retry_runner, slug, goal, preset_path)

      assert_equal(['model-lead', 'high'], scenario.root_settings)
      assert_equal(
        {
          'architect0' => ['model-architect', 'medium'],
          'implementer0' => ['model-implementer', 'xhigh']
        },
        scenario.member_threads
      )
      assert_equal(2, scenario.applied_presets.length)
      assert_equal(scenario.applied_presets.fetch(0), scenario.applied_presets.fetch(1))
      assert_equal(['lead', 'architect0', 'implementer0'], scenario.applied_presets.fetch(0).fetch('roles'))
      root = scenario.events.index(:root_created)
      members = scenario.events.index(:members_ready)
      lead_goal = scenario.events.index(:ensure_initial)
      assert_operator(root, :<, members)
      assert_operator(members, :<, lead_goal)
      assert_equal(1, scenario.turn_starts)

      journal = JSON.parse(File.read(runner.send(:creation_journal_file, slug)))
      assert_equal(3, journal.fetch('schema'))
      assert_equal(preset, journal.fetch('direct_team'))
      assert_equal('model-lead', journal.fetch('model'))
      assert_equal('high', journal.fetch('effort'))
    end
  end

  # Use the real Ruby helper invocation while retaining the existing in-memory
  # tmux and team doubles. The Go protocol fixture owns the no-resume proof.
  class LostRootDirectCreationRunner < DirectCreationRunner
    private

    def create_portal_thread(slug, **keywords)
      DevSession::Runner.instance_method(:create_portal_thread).bind_call(self, slug, **keywords)
    end
  end

  def test_direct_creation_adopts_lost_unmaterialized_root_before_members_and_one_goal
    with_workspace do |workspace|
      slug = '2026-09-22-lost-direct-root'
      goal = File.join(workspace, 'direct-goal.txt')
      File.write(goal, "Start the frozen Full team.\n")
      preset = recovery_direct_team_preset
      preset_path = File.join(workspace, 'direct-team.json')
      File.write(preset_path, JSON.generate(preset))
      File.chmod(0o600, preset_path)
      scenario = DirectCreationScenario.new
      scenario.lose_root_response = true
      runner = direct_creation_runner(workspace, scenario, runner_class: LostRootDirectCreationRunner)

      error = assert_raises(DevSession::Error) { start_direct_creation(runner, slug, goal, preset_path, exclusive: true) }
      assert_includes(error.message, 'successful root helper JSON was lost')
      partial = YAML.safe_load(File.read(File.join(workspace, 'work', slug, 'portal.yml')))
      assert_nil(partial.dig('codex', 'thread_id'))
      refute(partial.dig('creation', 'initial_goal_attempted'))
      assert_empty(scenario.member_threads)
      assert_equal(0, scenario.turn_starts)

      retry_runner = direct_creation_runner(workspace, scenario, runner_class: LostRootDirectCreationRunner)
      start_direct_creation(retry_runner, slug, goal, preset_path, exclusive: true)
      start_direct_creation(retry_runner, slug, goal, preset_path, exclusive: true)

      assert_equal(1, scenario.events.count(:root_created))
      assert_equal(1, scenario.events.count(:root_adopted))
      assert_operator(scenario.events.index(:root_adopted), :<, scenario.events.index(:members_ready))
      assert_operator(scenario.events.index(:members_ready), :<, scenario.events.index(:ensure_initial))
      assert_equal(['model-lead', 'high'], scenario.root_settings)
      assert_equal(%w[architect0 implementer0], scenario.member_threads.keys)
      assert_equal(1, scenario.turn_starts)
      assert_equal(1, scenario.ensure_commands.length)
      assert_includes(scenario.ensure_commands.first, '--start-unmaterialized')
      complete = YAML.safe_load(File.read(File.join(workspace, 'work', slug, 'portal.yml')))
      assert_equal('thread-direct', complete.dig('codex', 'thread_id'))
      assert_equal('ready', complete.dig('creation', 'state'))
      refute(complete.fetch('creation').key?('initial_goal_attempted'))
      assert(complete.dig('creation', 'initial_goal_sent'))
      journal = JSON.parse(File.read(runner.send(:creation_journal_file, slug)))
      assert_equal(preset, journal.fetch('direct_team'))
      assert_equal('ready', journal.fetch('state'))
    end
  end

  def test_adopted_root_does_not_repeat_an_uncertain_initial_goal
    [:response_lost_unmaterialized, :response_lost_materialized_exact,
     :response_lost_materialized_different].each do |outcome|
      with_workspace do |workspace|
        slug = '2026-09-22-uncertain-direct-goal'
        goal = File.join(workspace, 'direct-goal.txt')
        File.write(goal, "Start the frozen Full team.\n")
        preset_path = File.join(workspace, 'direct-team.json')
        File.write(preset_path, JSON.generate(recovery_direct_team_preset))
        File.chmod(0o600, preset_path)
        scenario = DirectCreationScenario.new
        scenario.lose_root_response = true
        scenario.queue_send(outcome)
        runner = direct_creation_runner(workspace, scenario, runner_class: LostRootDirectCreationRunner)
        assert_raises(DevSession::Error) { start_direct_creation(runner, slug, goal, preset_path, exclusive: true) }

        retry_runner = direct_creation_runner(workspace, scenario, runner_class: LostRootDirectCreationRunner)
        assert_raises(DevSession::Error) { start_direct_creation(retry_runner, slug, goal, preset_path, exclusive: true) }
        manifest_path = File.join(workspace, 'work', slug, 'portal.yml')
        attempted = YAML.safe_load(File.read(manifest_path))
        assert_equal('thread-direct', attempted.dig('codex', 'thread_id'))
        assert(attempted.dig('creation', 'initial_goal_attempted'))
        refute(attempted.dig('creation', 'initial_goal_sent'))
        retained_members = scenario.member_threads.dup

        if outcome == :response_lost_materialized_exact
          start_direct_creation(retry_runner, slug, goal, preset_path, exclusive: true)
          assert_equal('ready', YAML.safe_load(File.read(manifest_path)).dig('creation', 'state'))
        else
          error = assert_raises(DevSession::Error) { start_direct_creation(retry_runner, slug, goal, preset_path, exclusive: true) }
          expected = outcome == :response_lost_unmaterialized ? 'may already have been accepted' : 'different initial goal'
          assert_includes(error.message, expected)
          assert(YAML.safe_load(File.read(manifest_path)).dig('creation', 'initial_goal_attempted'))
        end
        assert_equal(1, scenario.events.count(:root_created))
        assert_equal(retained_members, scenario.member_threads)
        assert_equal(1, scenario.turn_starts)
        assert_includes(scenario.ensure_commands.first, '--start-unmaterialized')
        refute_includes(scenario.ensure_commands.last, '--start-unmaterialized')
      end
    end
  end

  def test_prompt_bearing_direct_snapshot_and_thread_flags
    with_workspace do |workspace|
      slug = '2026-09-22-custom-team'
      preset = direct_team_preset
      preset['leadInstructions'] = "Coordinate the team.\nWait for the request."
      preset['roles'] = %w[lead scribe0]
      preset['members'] = [{
        'role' => 'scribe', 'address' => 'scribe0', 'behavior' => 'general',
        'access' => 'read_only', 'purpose' => 'general',
        'instructions' => 'Summarize the assignment.',
        'model' => 'model-scribe', 'reasoningEffort' => 'high'
      }]
      commands = ThreadCommandRunner.new
      portal = File.join(workspace, 'package', 'bin', 'workspace-portal')
      FileUtils.mkdir_p(File.dirname(portal))
      File.write(portal, "#!/bin/sh\n")
      File.chmod(0o755, portal)
      runner = DevSession::Runner.new(
        workspace:, authority_dir: File.join(workspace, 'runtime-authority'),
        tmux: InertTmux.new, out: StringIO.new, err: StringIO.new,
        today: Date.new(2026, 9, 22),
        env: { 'XDG_STATE_HOME' => File.join(workspace, '.xdg-state') },
        cwd: workspace, portal_command: [portal], command_runner: commands
      )
      assert(runner.send(:valid_direct_team_preset?, preset))
      assert_equal('thread-frozen', runner.send(:create_portal_thread, slug,
        model: preset.fetch('leadModel'), effort: preset.fetch('leadEffort'),
        lead_instructions: preset.fetch('leadInstructions')))
      assert_equal('thread-frozen', runner.send(:create_portal_fork, slug, 'source-thread',
        model: preset.fetch('leadModel'), effort: preset.fetch('leadEffort'),
        lead_instructions: preset.fetch('leadInstructions')))
      commands.commands.each do |command|
        assert_equal(preset.fetch('leadInstructions'), command.fetch(command.index('--lead-instructions') + 1))
      end

      path = runner.send(:creation_journal_file, slug)
      journal = {
        'schema' => 3, 'slug' => slug, 'goal_sha256' => 'c' * 64,
        'run_codex' => true, 'state' => 'ready',
        'model' => preset.fetch('leadModel'), 'effort' => preset.fetch('leadEffort'),
        'direct_team' => preset
      }
      File.write(path, JSON.generate(journal))
      File.chmod(0o600, path)
      assert_equal(preset.fetch('leadInstructions'),
        runner.send(:frozen_direct_team_lead_instructions, slug, 'source-thread'))
      runner.ensure_tracking_files(slug)
      manifest = runner.send(:ensure_portal_manifest, slug)
      manifest['codex'] = { 'thread_id' => 'source-thread' }
      runner.send(:write_portal_manifest, slug, manifest)
      team_state = runner.send(:direct_team_state_path, slug)
      FileUtils.mkdir_p(File.dirname(team_state))
      File.write(team_state, "{}\n")
      commands.roster = {
        'workspace' => workspace, 'slug' => slug, 'rootThreadId' => 'source-thread',
        'leadInstructions' => 'Frozen from the source roster.'
      }
      assert_equal('Frozen from the source roster.',
        runner.send(:frozen_direct_team_lead_instructions, slug, 'source-thread'))
      preset['members'].first.delete('instructions')
      refute(runner.send(:valid_direct_team_preset?, preset))
    end
  end

  def test_cli_team_resolves_the_installed_direct_snapshot_without_hidden_lead_defaults
    with_workspace do |workspace|
      scenario = DirectCreationScenario.new
      scenario.catalog_preset = direct_team_preset
      package = File.join(workspace, 'package')
      portal = File.join(package, 'bin', 'workspace-portal')
      FileUtils.mkdir_p(File.dirname(portal))
      File.write(portal, "#!/bin/sh\n")
      File.chmod(0o755, portal)
      command_runner = DirectCreationCommandRunner.new(scenario)
      runner = DirectCreationRunner.new(
        workspace:,
        authority_dir: File.join(workspace, 'runtime-authority'),
        tmux: InertTmux.new,
        out: StringIO.new,
        err: StringIO.new,
        today: Date.new(2026, 9, 22),
        env: { 'XDG_STATE_HOME' => File.join(workspace, '.xdg-state') },
        cwd: workspace,
        portal_command: [portal],
        command_runner:,
        scenario:
      )

      resolved = runner.send(:resolve_current_direct_team!, 'delegated', model: nil, effort: nil)
      assert_equal(direct_team_preset, resolved)
      assert_equal(
        [portal, 'team-preset', '--package-root', package, '--team', 'delegated'],
        command_runner.commands.fetch(0)
      )
      error = assert_raises(DevSession::Error) do
        runner.send(:resolve_current_direct_team!, 'delegated', model: 'model-lead', effort: nil)
      end
      assert_match(/--model and --effort/, error.message)
      assert_equal(1, command_runner.commands.length)
    end
  end

  def test_cli_team_retry_keeps_frozen_snapshot_after_catalog_changes
    with_workspace do |workspace|
      slug = '2026-09-22-frozen-team-retry'
      goal = File.join(workspace, 'goal.txt')
      File.write(goal, "Start the team.\n")
      package = File.join(workspace, 'package')
      portal = File.join(package, 'bin', 'workspace-portal')
      FileUtils.mkdir_p(File.dirname(portal))
      File.write(portal, "#!/bin/sh\n")
      File.chmod(0o755, portal)
      scenario = DirectCreationScenario.new
      original = direct_team_preset
      original['id'] = 'lead_designed'
      original['roles'] << 'reviewer0'
      original['members'] << {
        'role' => 'reviewer', 'address' => 'reviewer0', 'behavior' => 'reviewer',
        'access' => 'read_only', 'model' => 'model-reviewer', 'reasoningEffort' => 'xhigh'
      }
      original['leadInstructions'] = 'Original frozen lead instructions.'
      original['members'].each do |member|
        member['purpose'] = { 'designer' => 'design', 'implementer' => 'implementation', 'reviewer' => 'review' }.fetch(member['behavior'])
        member['instructions'] = "Original frozen #{member['role']} instructions."
      end
      scenario.catalog_preset = original
      scenario.queue_send(:response_lost_materialized_exact)
      create_runner = lambda do |command_runner|
        runner = DirectCreationRunner.new(
          workspace:, authority_dir: File.join(workspace, 'runtime-authority'),
          tmux: InertTmux.new, out: StringIO.new, err: StringIO.new,
          today: Date.new(2026, 9, 22),
          env: { 'XDG_STATE_HOME' => File.join(workspace, '.xdg-state'), 'DEV_WORKSPACE_NAME' => 'demo' },
          cwd: workspace, portal_command: [portal], command_runner:, scenario:
        )
        runner.define_singleton_method(:prepare_provider_selection!) do |_slug, journal, provider|
          raise 'inherited provider changed' unless journal['provider'].nil? && provider.nil?
        end
        runner.define_singleton_method(:validate_retained_provider_selection!) do |_slug, _manifest, provider|
          raise 'inherited provider changed on retry' unless provider.nil?
        end
        runner
      end
      first_commands = DirectCreationCommandRunner.new(scenario)
      first = create_runner.call(first_commands)
      start = lambda do |runner, model|
        runner.start(slug, as_is: true, new: false, attach: false, run_codex: true,
          goal_file: goal, json: true, team: 'lead_designed', model:, effort: 'high',
          daybreak: true, paired_codex_daybreak: [File.join(workspace, 'viewer.sock'), workspace])
      end
      denied_commands = DirectCreationCommandRunner.new(scenario)
      denied_commands.define_singleton_method(:capture) do |argv, **_options|
        commands << argv
        raise DevSession::Error, 'Daybreak Blue requires the active viewer'
      end
      assert_raises(DevSession::Error) { start.call(create_runner.call(denied_commands), 'model-lead') }
      assert_equal(['team-preset'], denied_commands.commands.map { |command| command.fetch(1) })
      assert_empty(scenario.events)
      refute(File.exist?(first.send(:creation_journal_file, slug)))

      assert_raises(DevSession::Error) { start.call(first, 'model-lead') }
      projected = first_commands.commands.select { |command| command[1] == 'team-preset' }
      assert_equal(1, projected.length)
      runner_directory = File.dirname(DevSession::Runner.instance_method(:start).source_location.first)
      assert_equal(File.expand_path('../../bin/workspace-portal', runner_directory), projected.first.first)
      assert_equal(package, projected.first.fetch(projected.first.index('--package-root') + 1))
      assert_equal(File.join(workspace, 'viewer.sock'), projected.first.fetch(projected.first.index('--paired-daybreak-portal-socket') + 1))
      assert_equal('demo', projected.first.fetch(projected.first.index('--workspace-name') + 1))
      refute_includes(projected.first, '--provider')

      changed = JSON.parse(JSON.generate(original))
      changed['leadInstructions'] = 'New catalog instructions.'
      changed['members'].reject! { |member| member['role'] == 'architect' }
      changed['roles'].delete('architect0')
      changed['members'].first['instructions'] = 'Follow the new lead-owned brief.'
      changed['leadEffort'] = 'xhigh'
      scenario.catalog_preset = changed
      retry_commands = DirectCreationCommandRunner.new(scenario)
      retry_runner = create_runner.call(retry_commands)
      error = assert_raises(DevSession::Error) { start.call(retry_runner, 'another-model') }
      assert_match(/selection does not match/, error.message)
      start.call(retry_runner, 'model-lead')

      refute(retry_commands.commands.any? { |command| command[1] == 'team-preset' })
      assert(first_commands.commands.drop(1).all? { |command| command.first == portal })
      assert(retry_commands.commands.any? { |command| command[1, 2] == ['team', 'apply-preset'] })
      assert(retry_commands.commands.all? { |command| command.first == portal })
      assert_equal([original, original], scenario.applied_presets)
      assert_equal(%w[architect0 implementer0 reviewer0], scenario.member_threads.keys.sort)
      assert_equal(1, scenario.turn_starts)
    end
  end

  def test_cli_team_preset_uses_the_installed_direct_snapshot_instead_of_legacy_defaults
    with_workspace do |workspace|
      scenario = DirectCreationScenario.new
      scenario.catalog_preset = direct_team_preset
      package = File.join(workspace, 'package')
      portal = File.join(package, 'bin', 'workspace-portal')
      FileUtils.mkdir_p(File.dirname(portal))
      File.write(portal, "#!/bin/sh\n")
      File.chmod(0o755, portal)
      command_runner = DirectCreationCommandRunner.new(scenario)
      runner = DirectCreationRunner.new(
        workspace:,
        authority_dir: File.join(workspace, 'runtime-authority'),
        tmux: InertTmux.new,
        out: StringIO.new,
        err: StringIO.new,
        today: Date.new(2026, 9, 22),
        env: { 'XDG_STATE_HOME' => File.join(workspace, '.xdg-state') },
        cwd: workspace,
        portal_command: [portal],
        command_runner:,
        scenario:
      )
      slug = '2026-09-22-existing'
      runner.ensure_tracking_files(slug)
      manifest = runner.send(:ensure_portal_manifest, slug)
      manifest['codex'] = { 'thread_id' => 'existing-root' }
      manifest['creation'] = { 'state' => 'ready', 'initial_goal_sent' => true }
      runner.send(:write_portal_manifest, slug, manifest)

      result = runner.send(
        :invoke_team_command, slug, action: 'preset', preset: 'delegated',
        role: nil, address: nil, from: 'lead', to: nil, message: nil,
        model: nil, effort: nil, source_slug: nil, source_root_thread: nil
      )

      assert_equal(slug, JSON.parse(result).fetch('slug'))
      assert_equal(
        [portal, 'team-preset', '--package-root', package, '--team', 'delegated'],
        command_runner.commands.fetch(0)
      )
      apply = command_runner.commands.fetch(1)
	  assert_equal([portal, 'team', 'apply-preset'], apply.first(3))
      refute_includes(apply, '--preset')
      assert_equal(
        {
          'architect0' => ['model-architect', 'medium'],
          'implementer0' => ['model-implementer', 'xhigh']
        },
        scenario.member_threads
      )
    end
  end

  def test_member_cli_cannot_leave_its_roster_or_spoof_the_lead
    with_workspace do |workspace|
      calls = []
      runner_class = Class.new(DevSession::Runner) do
        define_method(:invoke_team_command) do |slug, **options|
          calls << [slug, options]
          'ok'
        end
      end
      runner = runner_class.new(
        workspace:,
        tmux: InertTmux.new,
        out: StringIO.new,
        err: StringIO.new,
        today: Date.new(2026, 9, 22),
        env: {
          'XDG_STATE_HOME' => File.join(workspace, '.xdg-state'),
          DevSession::ENV_SLUG => '2026-09-22-own-session',
          DevSession::ENV_MEMBER_ADDRESS => 'architect0'
        },
        cwd: workspace,
        portal_command: ['workspace-portal-test']
      )

      error = assert_raises(DevSession::Error) do
        runner.team('2026-09-22-other-session', action: 'list')
      end
      assert_match(/own session roster/, error.message)
      error = assert_raises(DevSession::Error) do
        runner.team('2026-09-22-own-session', action: 'assign', from: 'lead', to: 'architect0', message: 'No.')
      end
      assert_match(/own address/, error.message)
      assert_empty(calls)

      assert_equal(
        'ok',
        runner.team('2026-09-22-own-session', action: 'assign', from: 'architect0', to: 'lead', message: 'Status.', lifecycle: true)
      )
      assert_equal(['2026-09-22-own-session', 'architect0'], [calls.fetch(0).fetch(0), calls.fetch(0).fetch(1).fetch(:from)])
    end
  end

  def test_team_cli_waits_for_direct_creation_proof_before_mutating_roster
    with_workspace do |workspace|
      slug = '2026-09-22-pending-direct-team'
      calls = []
      runner_class = Class.new(DevSession::Runner) do
        define_method(:select_tmux_for_slug!) { |_selected| nil }
        define_method(:reject_conflicting_lifecycle_journal!) { |_selected| nil }
        define_method(:invoke_team_command) do |_selected, **_options|
          calls << :mutated
          'ok'
        end
      end
      runner = runner_class.new(
        workspace:, tmux: InertTmux.new, out: StringIO.new,
        err: StringIO.new, today: Date.new(2026, 9, 22),
        env: { 'XDG_STATE_HOME' => File.join(workspace, '.xdg-state') },
        cwd: workspace, portal_command: ['workspace-portal-test']
      )
      runner.ensure_tracking_files(slug)
      manifest = runner.send(:ensure_portal_manifest, slug)
      manifest['codex'] = {
        'thread_id' => 'direct-team-root', 'socket_path' => '/run/test/codex.sock',
        'client_version' => '0.160.0'
      }
      runner.send(:write_portal_manifest, slug, manifest)
      workspace_id = "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}"
      receipt_path = File.join(
        runner.instance_variable_get(:@workspace_state_root), 'portal',
        workspace_id, 'creations', "#{slug}.json"
      )
      FileUtils.mkdir_p(File.dirname(receipt_path))
      receipt = { 'schema' => 3, 'workspace' => workspace,
                  'request' => { 'slug' => slug }, 'state' => 'running' }
      File.write(receipt_path, JSON.generate(receipt))
      File.chmod(0o600, receipt_path)

      error = assert_raises(DevSession::Error) do
        runner.team(slug, action: 'add', role: 'architect', model: 'gpt-6-sol', effort: 'xhigh')
      end
      assert_match(/wait for session creation/, error.message)
      assert_empty(calls)

      receipt['state'] = 'ready'
      File.write(receipt_path, JSON.generate(receipt))
      assert_equal('ok', runner.team(slug, action: 'add', role: 'architect', model: 'gpt-6-sol', effort: 'xhigh'))
      assert_equal([:mutated], calls)
    end
  end

  def test_team_add_accepts_omitted_pair_and_rejects_partial_or_empty_flags
    with_workspace do |workspace|
      slug = '2026-09-22-optional-team-settings'
      calls = []
      runner_class = Class.new(DevSession::Runner) do
        define_method(:select_tmux_for_slug!) { |_selected| nil }
        define_method(:reject_conflicting_lifecycle_journal!) { |_selected| nil }
        define_method(:invoke_team_command) do |_selected, **options|
          calls << options
          'ok'
        end
      end
      runner = runner_class.new(workspace:, tmux: InertTmux.new, out: StringIO.new,
                                err: StringIO.new, today: Date.new(2026, 9, 22),
                                env: { 'XDG_STATE_HOME' => File.join(workspace, '.xdg-state') },
                                cwd: workspace, portal_command: ['workspace-portal-test'])
      runner.ensure_tracking_files(slug)
      manifest = runner.send(:ensure_portal_manifest, slug)
      manifest['codex'] = {
        'thread_id' => 'direct-team-root', 'socket_path' => '/run/test/codex.sock',
        'client_version' => '0.160.0'
      }
      runner.send(:write_portal_manifest, slug, manifest)
      assert_equal('ok', runner.team(slug, action: 'add', role: 'implementer'))
      assert_nil(calls.first[:model])
      assert_nil(calls.first[:effort])
      [{model: 'gpt-6-sol'}, {effort: 'high'}, {model: '', effort: 'high'},
       {model: 'gpt-6-sol', effort: ''}].each do |pair|
        assert_raises(DevSession::Error) { runner.team(slug, action: 'add', role: 'implementer', **pair) }
      end
      assert_equal(1, calls.length)
    end
  end

  private

  def managed_runner_for(workspace)
    DevSession::Runner.new(
      workspace:,
      tmux: InertTmux.new,
      out: StringIO.new,
      err: StringIO.new,
      today: Date.new(2026, 9, 22),
      env: { 'XDG_STATE_HOME' => File.join(workspace, '.xdg-state') },
      cwd: workspace
    )
  end

  def recovery_direct_team_preset
    preset = direct_team_preset
    preset['leadInstructions'] = 'Coordinate the frozen team and wait for the initial request.'
    preset.fetch('members').each do |member|
      member['purpose'] = member.fetch('behavior') == 'designer' ? 'design' : 'implementation'
      member['instructions'] = 'Wait for the lead assignment.'
    end
    preset
  end

  def direct_creation_runner(workspace, scenario, runner_class: DirectCreationRunner)
    runner_class.new(
      workspace:,
      authority_dir: File.join(workspace, 'runtime-authority'),
      tmux: InertTmux.new,
      out: StringIO.new,
      err: StringIO.new,
      today: Date.new(2026, 9, 22),
      env: { 'XDG_STATE_HOME' => File.join(workspace, '.xdg-state') },
      cwd: workspace,
      portal_command: ['workspace-portal-test'],
      command_runner: DirectCreationCommandRunner.new(scenario),
      scenario:
    )
  end

  def start_direct_creation(runner, slug, goal, preset_path, exclusive: false)
    runner.start(
      slug,
      as_is: true,
      new: false,
      attach: false,
      run_codex: true,
      goal_file: goal,
      json: true,
      exclusive:,
      team_preset: preset_path,
      model: 'model-lead',
      effort: 'high'
    )
  end

  def managed_creation_journal(slug, state:)
    journal = {
      'schema' => 2, 'slug' => slug, 'goal_sha256' => 'a' * 64,
      'run_codex' => true, 'state' => state, 'model' => 'model-lead',
      'effort' => 'high', 'agent_team_binding' => "v1.eyJ4IjoieSJ9.#{'b' * 64}",
      'agent_team_binding_digest' => 'b' * 64
    }
    journal['tmux_identity'] = 'c' * 64 if state == 'creating'
    journal
  end

  def direct_team_preset
    {
      'id' => 'delegated', 'name' => 'Full team',
      'description' => 'Lead, architect, and implementer threads.',
      'catalogDigest' => 'a' * 64, 'teamDigest' => 'b' * 64,
      'leadModel' => 'model-lead', 'leadEffort' => 'high',
      'roles' => %w[lead architect0 implementer0],
      'members' => [
        {
          'role' => 'architect', 'address' => 'architect0',
          'behavior' => 'designer', 'access' => 'read_only',
          'model' => 'model-architect', 'reasoningEffort' => 'medium'
        },
        {
          'role' => 'implementer', 'address' => 'implementer0',
          'behavior' => 'implementer', 'access' => 'workspace_write',
          'model' => 'model-implementer', 'reasoningEffort' => 'xhigh'
        }
      ]
    }
  end
end
