# frozen_string_literal: true

require_relative '../support/dev_session_test_case'

class DevSessionTest < Minitest::Test
  SNAJPAGENT_START_TEST_ID = '12345678-9abc-4def-8123-456789abcdef'
  SNAJPAGENT_START_TEST_SLUG = '2026-12-19-cli-fixture'

  def test_snajpagent_start_passes_private_full_and_solo_selection_and_exact_request
    with_snajpagent_start_cli do |run, capture, goal_file, _fixture|
      %w[delegated_4 solo].each_with_index do |team, index|
        provider = team == 'solo' ? 'openai' : 'fixture-gateway'
        id = SNAJPAGENT_START_TEST_ID.sub(/.$/, index.to_s)
        options = ['--as-is', '--json', '--no-attach', '--sensitive', '--goal-file', goal_file,
                   '--request-id', id, '--team', team, '--provider', provider,
                   '--model', 'test-model', '--effort', 'low']
        status, out, err = run.call([SNAJPAGENT_START_TEST_SLUG, '--backend=snajpagent', *options])
        assert_equal 0, status, err
        assert_equal({ 'state' => 'ready', 'requestId' => id,
                       'receiptId' => 'a' * 64, 'attempt' => 1, 'slug' => SNAJPAGENT_START_TEST_SLUG,
                       'canonicalUrl' => "/#{SNAJPAGENT_START_TEST_SLUG}/",
                       'url' => "/creations/#{id}/" }, JSON.parse(out))
        assert_includes err, "Request #{id} for #{SNAJPAGENT_START_TEST_SLUG}"
        refute_includes out + err, 'synthetic private goal'
        call = JSON.parse(File.readlines(capture).last)
        refute_includes call.fetch('argv'), goal_file
        refute_includes call.fetch('argv').join(' '), 'synthetic private goal'
        assert_equal({ 'requestId' => id, 'slug' => SNAJPAGENT_START_TEST_SLUG,
                       'goal' => 'synthetic private goal', 'daybreak' => false, 'sensitive' => true,
                       'team' => team, 'provider' => provider, 'model' => 'test-model', 'effort' => 'low' }, call.fetch('request'))
      end
    end
  end

  def test_snajpagent_start_refuses_nonregular_or_oversized_goal_files_before_helper
    with_snajpagent_start_cli do |run, capture, goal_file, fixture|
      link = File.join(fixture, 'goal-link')
      fifo = File.join(fixture, 'goal-fifo')
      File.symlink(goal_file, link)
      File.mkfifo(fifo, 0o600)
      File.write(goal_file, 'x' * (DevSession::MAX_MESSAGE_BYTES + 1))
      args = [SNAJPAGENT_START_TEST_SLUG, '--backend', 'snajpagent', '--as-is', '--goal-file']
      { link => 'is a symlink', fifo => 'is not a stable regular file', goal_file => 'exceeds' }.each do |path, message|
        status, out, err = run.call([*args, path])
        assert_equal 1, status
        assert_empty out
        assert_includes err, message
      end
      refute_path_exists capture
    end
  end

  def test_snajpagent_start_keeps_original_request_on_lost_or_crossed_response
    with_snajpagent_start_cli do |run, capture, goal_file, fixture|
      args = [SNAJPAGENT_START_TEST_SLUG, '--backend', 'snajpagent', '--as-is', '--json',
              '--goal-file', goal_file, '--request-id', SNAJPAGENT_START_TEST_ID]
      %w[lost crossed].each do |mode|
        File.write(File.join(fixture, 'mode'), mode)
        status, out, err = run.call(args)
        assert_equal 75, status
        assert_equal({ 'state' => 'unconfirmed', 'requestId' => SNAJPAGENT_START_TEST_ID,
                       'slug' => SNAJPAGENT_START_TEST_SLUG, 'url' => "/creations/#{SNAJPAGENT_START_TEST_ID}/" }, JSON.parse(out))
        assert_includes err, 'Keep the same request ID and dated slug.'
        refute_includes out + err, 'synthetic private goal'
      end
      requests = File.readlines(capture).map { |line| JSON.parse(line).fetch('request') }
      assert_equal 2, requests.length
      assert_equal requests.first, requests.last
      refute requests.first.key?('team')
    end
  end

  def test_snajpagent_start_rejects_duplicate_and_unavailable_options_before_helper
    with_snajpagent_start_cli do |run, capture, goal_file, _fixture|
      args = [SNAJPAGENT_START_TEST_SLUG, '--backend', 'snajpagent', '--as-is', '--goal-file', goal_file]
      invalid_options = [
        %w[--backend codex], %w[--team solo --team solo], %w[--attach --no-attach],
        %w[--no-codex], %w[--creation-receipt-id receipt], ['--goal=synthetic private goal'],
        %w[--json --attach], %w[--request-id bad-uuid], %w[--new]
      ]
      invalid_options.each do |options|
        status, out, err = run.call([*args, *options])
        assert_equal 1, status, err
        assert_empty out
        refute_includes err, 'synthetic private goal'
      end
      status, out, err = run.call([SNAJPAGENT_START_TEST_SLUG, '--backend', 'snajpagent', '--as-is'])
      assert_equal 1, status
      assert_empty out
      assert_includes err, 'Use --goal-file'
      status, out, = run.call(%w[--backend snajpagent --help])
      assert_equal 0, status
      assert_includes out, '--request-id UUID'
      refute_path_exists capture
    end
  end

  def test_snajpagent_start_ignores_selectors_used_as_ordinary_option_values
    %w[--goal-file --goal-f --provider].each do |option|
      cli = DevSession::CLI.new(['name', option, '--backend=snajpagent'])
      refute cli.send(:snajpagent_start_selected?)
    end
  end

  def test_snajpagent_start_prompts_at_terminal_and_uses_normal_attach_after_ready
    with_snajpagent_start_cli do |run, capture, _goal_file, fixture|
      status, out, err = run.call(%w[cli-fixture --new --backend snajpagent], terminal: true)
      assert_equal 0, status, err
      assert_includes err, 'Initial request: '
      call = JSON.parse(File.readlines(capture).fetch(0))
      request = call.fetch('request')
      assert_match DevSession::SNAJPAGENT_START_ID, request.fetch('requestId')
      assert_equal "#{Date.today.iso8601}-cli-fixture", request.fetch('slug')
      assert_equal 'synthetic private goal', request.fetch('goal')
      assert_includes out, "portal: https://fixture.example/#{request.fetch('slug')}/"
      assert_equal ['--workspace', 'fixture', 'attach', request.fetch('slug'), '--as-is'],
                   JSON.parse(File.read(File.join(fixture, 'attach')))
      refute_includes out + err, 'synthetic private goal'
    end
  end

  def test_snajpagent_restart_confirms_exact_pair_and_does_not_hold_transition
    with_snajpagent_start_cli do |run, capture, _goal_file, _fixture|
      args = [SNAJPAGENT_START_TEST_SLUG, '--backend', 'snajpagent', '--update']
      status, out, err = run.call(args, command: 'restart', terminal: true, input_text: "y\n")
      assert_equal 0, status, err
      assert_includes out, 'This session is now running Snajpagent 2.0.'
      assert_includes err, 'Snajpagent 1.0 → 2.0'
      assert_includes err, 'Agents have up to five minutes to finish their work. ' \
                           'If the portal can’t verify a safe restart by then, the session keeps running. ' \
                           'You may lose unsaved terminal input or media. ' \
                           'If recovery fails after shutdown, the session may stay stopped.'
      calls = File.readlines(capture).map { |line| JSON.parse(line) }
      assert_equal ['snajpagent-restart-update'] * 2, calls.map { |call| call.fetch('argv').first }
      assert_equal [
        {'action' => 'offer', 'slug' => SNAJPAGENT_START_TEST_SLUG},
        {'action' => 'submit', 'slug' => SNAJPAGENT_START_TEST_SLUG, 'targetId' => 'c' * 64}
      ], calls.map { |call| call.fetch('request') }
    end
  end

  def test_snajpagent_restart_interrupts_only_from_its_first_confirmed_offer
    with_snajpagent_start_cli do |run, capture, _goal_file, fixture|
      File.write(File.join(fixture, 'mode'), 'interrupt')
      args = [SNAJPAGENT_START_TEST_SLUG, '--backend', 'snajpagent', '--update']
      status, _, err = run.call(args, command: 'restart', terminal: true, input_text: "y\n")
      assert_equal 0, status, err
      assert_includes err, 'Snajpagent 1.0 → 2.0'
      assert_includes err, 'After 4 minutes 45 seconds, the portal can interrupt work that’s still running. ' \
                           'Commands may already have taken effect. If the portal can’t verify a safe restart within five minutes, ' \
                           'the session keeps running. Active goals stay paused even if the restart fails. ' \
                           'You may lose unsaved terminal input or media. ' \
                           'If recovery fails after shutdown, the session may stay stopped.'
      assert_equal({
        'action' => 'submit', 'slug' => SNAJPAGENT_START_TEST_SLUG, 'targetId' => 'c' * 64, 'allowInterrupt' => true
      }, JSON.parse(File.readlines(capture).last).fetch('request'))
      status, _, err = run.call([*args, '--retry', 'a' * 64], command: 'restart', terminal: true, input_text: "y\n")
      assert_equal 0, status, err
      assert_includes err, 'Retrying uses the original deadline.'
      refute_includes err, 'the portal can interrupt work'
      assert_equal({
        'action' => 'submit', 'slug' => SNAJPAGENT_START_TEST_SLUG, 'targetId' => 'c' * 64, 'receiptId' => 'a' * 64
      }, JSON.parse(File.readlines(capture).last).fetch('request'))
    end
  end

  def test_snajpagent_restart_goal_notice_keeps_restart_and_resume_results_separate
    with_snajpagent_start_cli do |run, capture, _goal_file, fixture|
      args = [SNAJPAGENT_START_TEST_SLUG, '--backend', 'snajpagent', '--update']
      %w[resumed lost_goal].each do |mode|
        File.write(File.join(fixture, 'mode'), mode)
        status, out, err = run.call(args, command: 'restart', terminal: true, input_text: "y\n")
        assert_equal 0, status, err
        assert_includes out, 'This session is now running Snajpagent 2.0.'
        assert_includes out, mode == 'resumed' ? 'The goal resumed.' : 'The update could not confirm that the goal resumed.'
        assert_includes err, 'After a successful restart, the update may resume one eligible goal it paused between turns. Other paused goals stay paused.'
        assert_equal({
          'action' => 'submit', 'slug' => SNAJPAGENT_START_TEST_SLUG, 'targetId' => 'c' * 64,
          'allowInterrupt' => true, 'allowGoalResume' => true
        }, JSON.parse(File.readlines(capture).last).fetch('request'))
      end
    end
  end

  def test_snajpagent_restart_cli_status_reports_uncertainty_without_submitting
    with_snajpagent_start_cli do |run, capture, _goal_file, fixture|
      args = [SNAJPAGENT_START_TEST_SLUG, '--backend', 'snajpagent', '--update', '--status']
      %w[held_goal complete_goal].each do |mode|
        File.write(File.join(fixture, 'mode'), mode)
        status, out, err = run.call(args, command: 'restart', terminal: false)
        assert_equal 0, status, err
        result = JSON.parse(out)
        assert_equal(mode == 'held_goal' ? 'paused' : 'complete', result['state'])
        assert_equal 'unconfirmed', result['goalResumeOutcome']
        assert_includes result['error'], 'Commands may already have taken effect.'
        refute_includes result['error'], 'stay paused'
      end
      assert_equal %w[status status], File.readlines(capture).map { |line| JSON.parse(line).fetch('request').fetch('action') }
    end
  end

  def test_snajpagent_restart_requires_confirmation_and_explicit_matching_retry
    with_snajpagent_start_cli do |run, capture, _goal_file, _fixture|
      args = [SNAJPAGENT_START_TEST_SLUG, '--backend', 'snajpagent', '--update']
      result, _, reason = run.call(args, command: 'restart', terminal: true, input_text: "n\n")
      assert_equal 1, result
      assert_includes reason, 'was not confirmed'
      result, _, reason = run.call([*args, '--retry', 'b' * 64], command: 'restart', terminal: true)
      assert_equal 1, result
      assert_includes reason, 'does not match'
      result, _, reason = run.call([*args, '--rollback'], command: 'restart', terminal: true)
      assert_equal 1, result
      assert_includes reason, 'Invalid restart option'
      calls = File.readlines(capture).map { |line| JSON.parse(line).fetch('request') }
      assert_equal %w[offer status], calls.map { |call| call.fetch('action') }
      result, out, reason = run.call([*args, '--retry', 'a' * 64], command: 'restart', terminal: true, input_text: "y\n")
      assert_equal 0, result, reason
      assert_includes out, 'This session is now running Snajpagent 2.0.'
      assert_includes reason, 'Snajpagent 1.0 → 2.0'
      assert_includes reason, 'Retrying uses the original deadline. You may lose unsaved terminal input or media. ' \
                              'If recovery fails after shutdown, the session may stay stopped.'
      refute_includes reason, 'Agents have up to five minutes'
      refute_includes reason, 'the session keeps running'
      assert_equal({
        'action' => 'submit', 'slug' => SNAJPAGENT_START_TEST_SLUG, 'targetId' => 'c' * 64,
        'receiptId' => 'a' * 64
      }, JSON.parse(File.readlines(capture).last).fetch('request'))
    end
  end

  def test_snajpagent_restart_refuses_unqualified_or_crossed_offers_without_submit
    with_snajpagent_start_cli do |run, capture, _goal_file, fixture|
      args = [SNAJPAGENT_START_TEST_SLUG, '--backend', 'snajpagent', '--update']
      %w[unsupported crossed].each do |mode|
        File.write(File.join(fixture, 'mode'), mode)
        result, out, reason = run.call(args, command: 'restart', terminal: true)
        assert_equal 1, result
        assert_empty out
        refute_includes reason, '[y/N]'
      end
      assert_equal %w[offer offer], File.readlines(capture).map { |line| JSON.parse(line).dig('request', 'action') }
    end
  end

  private

  def with_snajpagent_start_cli
    with_workspace do |workspace|
      fixture = File.join(workspace, 'start-fixture')
      package = File.join(fixture, 'package')
      profile = File.join(fixture, 'profile')
      transition = File.join(fixture, 'transition.lock')
      portal = File.join(package, 'bin', 'workspace-portal')
      capture = File.join(fixture, 'calls')
      goal_file = File.join(fixture, 'goal.txt')
      FileUtils.mkdir_p(File.dirname(portal))
      File.symlink(package, profile)
      File.write(transition, '', perm: 0o600)
      File.write(goal_file, "synthetic private goal\n", perm: 0o600)
      File.write(portal, <<~RUBY)
        #!#{RbConfig.ruby}
        require 'json'
        lock = ARGV.fetch(ARGV.index('--transition-lock') + 1)
        File.open(lock, 'r') { |file| abort 'transition still locked' unless file.flock(File::LOCK_EX | File::LOCK_NB) }
        request = JSON.parse($stdin.read)
        File.open(#{capture.inspect}, 'a') { |file| file.puts JSON.generate(argv: ARGV, request: request) }
        mode = File.join(#{fixture.inspect}, 'mode')
        mode = File.read(mode) if File.file?(mode)
        if ARGV.first == 'snajpagent-restart-update'
          slug = mode == 'crossed' ? '2026-12-19-other' : request.fetch('slug')
          result = {slug: slug}
          if mode == 'unsupported'
            puts JSON.generate(result.merge(error: 'There’s no compatible update for this session.'))
            exit
          end
          target = {targetId: 'c' * 64, sourceVersion: '1.0', targetVersion: '2.0'}
          if %w[interrupt resumed lost_goal].include?(mode)
            result[:interruptAvailable] = true
          end
          result[:goalResumeAvailable] = true if %w[resumed lost_goal].include?(mode)
          if request.fetch('action') == 'offer'
            puts JSON.generate(result.merge(target))
          else
            state = request['action'] == 'submit' || mode == 'complete_goal' ? 'complete' : 'paused'
            if %w[held_goal complete_goal].include?(mode)
              result[:goalResumeOutcome] = 'unconfirmed'
              result[:error] = 'The update may have interrupted work. Commands may already have taken effect.'
            end
            if request['allowGoalResume']
              result[:goalResumeOutcome] = 'resumed' if mode == 'resumed'
              result[:goalResumeOutcome] = 'unconfirmed' if mode == 'lost_goal'
            end
            puts JSON.generate(result.merge(kind: 'restart-update', state: state, receiptId: 'a' * 64,
                                            updateRetryable: state == 'paused', options: target))
          end
          exit
        end
        abort request.fetch('goal') if mode == 'lost'
        id, slug = request.values_at('requestId', 'slug')
        slug = '2026-12-19-crossed' if mode == 'crossed'
        puts JSON.generate(state: 'ready', requestId: id, slug: slug, url: "/creations/\#{id}/",
                           receiptId: 'a' * 64, attempt: 1, canonicalUrl: "/\#{slug}/")
      RUBY
      File.chmod(0o700, portal)
      attach = File.join(package, 'bin', 'dev-session')
      File.write(attach, "#!#{RbConfig.ruby}\nrequire 'json'\nFile.write(#{File.join(fixture, 'attach').inspect}, JSON.generate(ARGV))\n")
      File.chmod(0o700, attach)
      globals = ['--require-runtime', '--workspace', workspace, '--host-profile', profile,
                 '--expected-host-generation', package, '--expected-host-profile-token', DevWorkspaceProfileIdentity.token(profile),
                 '--transition-lock', transition, '--authority-dir', File.join(fixture, 'authority'),
                 '--codex-socket', File.join(fixture, 'codex.sock'), '--portal-base-url', 'https://fixture.example',
                 '--tmux-socket', File.join(fixture, 'tmux.sock'), '--codex-version', '0.160.0',
                 '--codex-command', RbConfig.ruby, '--portal-command', portal]
      env = { 'DEV_WORKSPACE_NAME' => 'fixture', 'DEV_WORKSPACES_CONFIG' => File.join(fixture, 'registry'),
              'DEV_WORKSPACES_STATE' => fixture }
      run = lambda do |args, terminal: false, command: 'start', input_text: "synthetic private goal\n"|
        input, out, err = StringIO.new(input_text), StringIO.new, StringIO.new
        input.define_singleton_method(:tty?) { terminal }
        out.define_singleton_method(:tty?) { terminal }
        cli = DevSession::CLI.new([*globals, '--', command, *args], input:, out:, err:, env:)
        [cli.run, out.string, err.string]
      end
      yield run, capture, goal_file, fixture
    end
  end
end
