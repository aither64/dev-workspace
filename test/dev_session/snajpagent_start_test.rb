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
      run = lambda do |args, terminal: false|
        input, out, err = StringIO.new("synthetic private goal\n"), StringIO.new, StringIO.new
        input.define_singleton_method(:tty?) { terminal }
        out.define_singleton_method(:tty?) { terminal }
        cli = DevSession::CLI.new([*globals, '--', 'start', *args], input:, out:, err:, env:)
        [cli.run, out.string, err.string]
      end
      yield run, capture, goal_file, fixture
    end
  end
end
