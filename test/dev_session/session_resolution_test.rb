# frozen_string_literal: true

require_relative '../support/dev_session_test_case'
require 'timeout'

class DevSessionTest < Minitest::Test
  def test_tasks_check_every_commit_message_and_addition
    with_workspace do |workspace|
      output = StringIO.new
      runner = runner_for(workspace, out: output)
      create_bare_repo(workspace, 'project')
      path = File.join(workspace, 'source-project')
      git = ['git', '-C', path]
      rev = -> { git_capture_success(*git, 'rev-parse', 'HEAD').strip }
      reference = "DEV-#{42}"
      commit = lambda do |text, message|
        File.binwrite(File.join(path, 'README.md'), text)
        Tempfile.create('message') do |file|
          file.write(message)
          file.close
          assert_git_success(*git, 'commit', '-a', '-F', file.path)
        end
        rev.call
      end
      base = rev.call
      File.write(File.join(path, '.gitattributes'), "README.md -diff\n")
      assert_git_success(*git, 'add', '.gitattributes')
      first = commit.call("++private #{reference}\n", 'add text')
      last = commit.call("X#{reference} #{reference}b\n", "remove it\n\npeer/#{reference}")
      assert_raises(DevSession::Error) { runner.check_task_refs(path, base, last) }
      assert_includes output.string, "#{first} addition #{reference}"
      assert_includes output.string, "#{last} message #{reference}"
      refute_includes output.string, 'private'
      refute_includes output.string, "#{last} addition"
      clean = commit.call("ordinary text\n", 'publish')
      runner.check_task_refs(path, last, clean)
      assert_includes output.string, "No task references in #{last}..#{clean}"
      assert_raises(DevSession::Error) { runner.check_task_refs(path, clean, first) }
      assert_raises(DevSession::Error) { runner.check_task_refs(path, 'master', clean) }
      assert_raises(DevSession::Error) { runner.check_task_refs(path, base, 'f' * 40) }
    end
  end

  def test_tasks_keep_session_origin_for_peer_reads
    with_workspace do |workspace|
      output = StringIO.new
      runner = runner_for(workspace, out: output, env: {
        'DEV_SESSION_PORTAL_COMMAND' => '/test/portal',
        'DEV_SESSION_SLUG' => 'current',
        'DEV_SESSION_WORKSPACE' => workspace,
        'DEV_SESSION_MEMBER_ADDRESS' => 'builder0'
      })
      runner.ensure_tracking_files('current')
      runner.ensure_tracking_files('peer')
      commands = []
      fake = Object.new
      fake.define_singleton_method(:capture) do |argv, input:|
        commands << [argv, JSON.parse(input)]
        ['{"items":[]}']
      end
      runner.instance_variable_set(:@command_runner, fake)
      runner.tasks('peer', as_is: true, request: '{"action":"list"}')
      argv, body = commands.fetch(0)
      assert_equal ['--actor', 'builder0'], argv.last(2)
      assert_equal 'current', argv[argv.index('--session-slug') + 1]
      assert_equal({ 'action' => 'list', 'session' => 'peer' }, body)
      assert_equal '{"items":[]}', output.string
      assert_raises(DevSession::Error) { runner.tasks('peer', as_is: true, request: '[]') }
    end
  end

  def test_slug_validation_rejects_paths_and_tmux_targets
    with_workspace do |workspace|
      runner = runner_for(workspace)

      assert_raises(DevSession::Error) do
        runner.build_slug('../escape', as_is: false)
      end

      assert_raises(DevSession::Error) do
        runner.build_slug('demo:1', as_is: false)
      end
    end
  end

  def test_lookup_slug_reports_ambiguity
    with_workspace do |workspace|
      FileUtils.mkdir_p(File.join(workspace, 'work', '2026-06-05-demo'))
      FileUtils.mkdir_p(File.join(workspace, 'worktrees', '2026-06-06-demo'))

      runner = runner_for(workspace)
      error = assert_raises(DevSession::Error) do
        runner.lookup_slug('demo', as_is: false)
      end

      assert_match(/ambiguous/, error.message)
      assert_match(/2026-06-05-demo/, error.message)
      assert_match(/2026-06-06-demo/, error.message)
    end
  end

  def test_lookup_slug_ignores_an_unsafe_legacy_managed_session_name
    with_workspace do |workspace|
      tmux = ManagedTmux.new('x/2026-06-06-demo', workspace:)
      runner = runner_for(workspace, tmux:)

      error = assert_raises(DevSession::Error) do
        runner.lookup_slug('demo', as_is: false)
      end

      assert_match(/no slug found/, error.message)
    end
  end

  def test_start_slug_resolution_reuses_existing_unique_match
    with_workspace do |workspace|
      FileUtils.mkdir_p(File.join(workspace, 'work', '2026-06-05-service-health-checks'))

      runner = runner_for(workspace)

      assert_equal(
        '2026-06-05-service-health-checks',
        runner.resolve_start_slug('service-health-checks', as_is: false, new: false)
      )
    end
  end

  def test_start_slug_resolution_creates_today_slug_when_no_match_exists
    with_workspace do |workspace|
      runner = runner_for(workspace)

      assert_equal(
        '2026-06-06-demo',
        runner.resolve_start_slug('demo', as_is: false, new: false)
      )
    end
  end

  def test_start_slug_resolution_reports_ambiguity
    with_workspace do |workspace|
      FileUtils.mkdir_p(File.join(workspace, 'work', '2026-06-05-demo'))
      FileUtils.mkdir_p(File.join(workspace, 'work', '2026-06-06-demo'))

      runner = runner_for(workspace)
      error = assert_raises(DevSession::Error) do
        runner.resolve_start_slug('demo', as_is: false, new: false)
      end

      assert_match(/ambiguous/, error.message)
    end
  end

  def test_start_new_uses_today_slug_despite_existing_matches
    with_workspace do |workspace|
      FileUtils.mkdir_p(File.join(workspace, 'work', '2026-06-04-demo'))
      FileUtils.mkdir_p(File.join(workspace, 'work', '2026-06-05-demo'))

      runner = runner_for(workspace)

      assert_equal(
        '2026-06-06-demo',
        runner.resolve_start_slug('demo', as_is: false, new: true)
      )
    end
  end

  def test_start_new_reuses_today_slug_when_it_already_exists
    with_workspace do |workspace|
      FileUtils.mkdir_p(File.join(workspace, 'work', '2026-06-06-demo'))

      runner = runner_for(workspace)

      assert_equal(
        '2026-06-06-demo',
        runner.resolve_start_slug('demo', as_is: false, new: true)
      )
    end
  end

  def test_start_new_and_as_is_are_mutually_exclusive
    with_workspace do |workspace|
      runner = runner_for(workspace)

      error = assert_raises(DevSession::Error) do
        runner.resolve_start_slug('demo', as_is: true, new: true)
      end

      assert_match(/cannot be used together/, error.message)
    end
  end

  def test_start_new_rejects_dated_slug
    with_workspace do |workspace|
      runner = runner_for(workspace)

      error = assert_raises(DevSession::Error) do
        runner.resolve_start_slug('2026-06-05-demo', as_is: false, new: true)
      end

      assert_match(/requires a short name/, error.message)
    end
  end

  def test_start_as_is_rejects_an_unsafe_slug
    with_workspace do |workspace|
      runner = runner_for(workspace)

      error = assert_raises(DevSession::Error) do
        runner.resolve_start_slug('../escape', as_is: true, new: false)
      end

      assert_match(/invalid slug/, error.message)
    end
  end

  def test_start_rejects_json_attach_before_creating_session_state
    with_workspace do |workspace|
      slug = '2026-06-06-demo'

      error = assert_raises(DevSession::Error) do
        runner_for(workspace).start(
          slug,
          as_is: true,
          new: false,
          attach: true,
          run_codex: false,
          json: true
        )
      end

      assert_match(/--json cannot be combined with --attach/, error.message)
      refute(File.exist?(File.join(workspace, 'work', slug)))
      refute(File.exist?(File.join(workspace, 'worktrees', slug)))
    end
  end

  def test_tracking_files_are_created_once
    with_workspace do |workspace|
      runner = runner_for(workspace)
      slug = '2026-06-06-demo'

      runner.ensure_tracking_files(slug)
      plan = File.join(workspace, 'work', slug, 'plan.md')
      state = File.join(workspace, 'work', slug, 'state.md')

      File.write(plan, "custom plan\n")
      runner.ensure_tracking_files(slug)

      assert_equal("custom plan\n", File.read(plan))
      assert_includes(File.read(state), '## Commands run')
      assert_match(/\A---\nlifecycle: active\n---\n/, File.read(state))
      assert(File.directory?(File.join(workspace, 'worktrees', slug)))
    end
  end

  def test_start_creates_a_portal_manifest_and_prints_the_stable_url
    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      out = StringIO.new
      # A genuinely fresh terminal fixture, rather than a manifestless live
      # session that ordinary start must now refuse to adopt.
      tmux_class = Class.new(PartialCreateTmux) do
        def capture(*args, **options)
          if args.first == 'split-window'
            @split_attempts += 1
            return ["%right#{@split_attempts}\n", '', nil]
          end

          super
        end

        def windows(_session)
          []
        end
      end
      tmux = tmux_class.new(slug, workspace:)
      runner = DevSession::Runner.new(
        workspace:,
        tmux:,
        out:,
        err: StringIO.new,
        today: TODAY,
        env: {},
        portal_url: 'https://workspace.example.test/'
      )

      runner.start(slug, as_is: true, new: false, attach: false, run_codex: false)

      manifest = YAML.safe_load(File.read(File.join(workspace, 'work', slug, 'portal.yml')))
      assert_equal(1, manifest['schema'])
      assert_equal(slug, manifest['slug'])
      assert_equal([], manifest.fetch('repositories'))
      assert_equal([], manifest.fetch('artifacts'))
      refute(manifest.key?('codex'))
      refute(manifest.key?('creation'))
      refute(File.exist?(runner.send(:creation_journal_file, slug)))
      refute(manifest.key?('tmux'))
      assert_includes(out.string, "portal: https://workspace.example.test/#{slug}/")
    end
  end

  def test_tmux_socket_can_come_from_deployment_environment
    with_workspace do |workspace|
      socket = '/run/dev-workspace-tmux/tmux.sock'
      runner = DevSession::Runner.new(
        workspace:,
        out: StringIO.new,
        err: StringIO.new,
        today: TODAY,
        env: { 'DEV_SESSION_TMUX_SOCKET' => socket }
      )

      assert_equal(socket, runner.instance_variable_get(:@tmux).socket)
    end
  end

  def test_portal_runtime_mode_fails_closed_and_propagates_to_sessions
    with_workspace do |workspace|
      error = assert_raises(DevSession::Error) do
        DevSession::Runner.new(
          workspace:,
          tmux: NullTmux.new,
          require_runtime: true,
          out: StringIO.new,
          err: StringIO.new,
          env: {}
        )
      end
      assert_includes(error.message, 'portal runtime configuration is incomplete')

      error = assert_raises(DevSession::Error) do
        DevSession::Runner.new(
          workspace:,
          tmux: NullTmux.new,
          authority_dir: '/run/workspace-authority',
          tmux_socket: '/run/workspace-tmux/tmux.sock',
          codex_socket: '/run/workspace-codex/app-server.sock',
          codex_version: '0.152.1',
          codex_command: '/bin/true',
          portal_command: ['/run/current-system/sw/bin/workspace-portal'],
          cluster_providers: {
            'alpha' => File.join(workspace, 'missing-devcluster'),
            'beta' => RbConfig.ruby
          },
          require_runtime: true,
          out: StringIO.new,
          err: StringIO.new,
          env: {}
        )
      end
      assert_equal('portal runtime commands are unavailable: alpha-devcluster', error.message)

      runner = DevSession::Runner.new(
        workspace:,
        tmux: NullTmux.new,
        authority_dir: '/run/workspace-authority',
        tmux_socket: '/run/workspace-tmux/tmux.sock',
        codex_socket: '/run/workspace-codex/app-server.sock',
        codex_version: '0.152.1',
        codex_command: '/bin/true',
        portal_command: ['/run/current-system/sw/bin/workspace-portal'],
        cluster_providers: { 'alpha' => RbConfig.ruby, 'beta' => RbConfig.ruby },
        require_runtime: true,
        out: StringIO.new,
        err: StringIO.new,
        env: {}
      )
      environment = runner.send(:session_environment, '2026-06-06-demo')
      contract = JSON.parse(
        File.read(File.expand_path('../../portal/internal/session/runtime-contract.json', __dir__))
      )
      assert_equal(
        DevSession::MAX_MESSAGE_BYTES,
        contract.fetch('maxMessageBytes')
      )
      assert_equal(
        DevSession::TRACKING_MAX_SIZE,
        contract.fetch('trackingMaxBytes')
      )
      assert_equal(
        DevSession::AGENT_TEAM_PERSISTED_SCALAR_MAX_BYTES,
        contract.fetch('agentTeamRegistration').fetch('maxPersistedScalarBytes')
      )
      assert_equal(
        DevSession::LIFECYCLE_JOURNALS,
        contract.fetch('lifecycleJournals')
      )
      expected_journals = contract.fetch('lifecycleJournals').to_h do |journal|
        [journal.fetch('command'), journal.fetch('name')]
      end
      assert_equal(expected_journals, DevSession::LIFECYCLE_JOURNAL_NAMES)
      assert_equal(%w[archive delete revive], expected_journals.keys.sort)
      assert_equal(expected_journals.length, expected_journals.values.uniq.length)
      expected_journals.each do |command, name|
        assert_equal(
          File.join(workspace, 'worktrees', '.locks', "2026-06-06-demo.#{name}.json"),
          runner.send(:lifecycle_journal_file, '2026-06-06-demo', command)
        )
      end
      environment_keys = contract.fetch('threadEnvironmentKeys')
      assert_equal(environment_keys.sort, environment.keys.sort)
      assert_equal(
        (environment_keys - [DevSession::ENV_REQUIRE_RUNTIME]).sort,
        DevSession::THREAD_ENV_ARGUMENTS.keys.sort
      )
      assert_equal('1', environment.fetch(DevSession::ENV_REQUIRE_RUNTIME))
      assert_equal(
        DevSession::DEFAULT_PORTAL_BASE_URL,
        environment.fetch(DevSession::ENV_PORTAL_BASE_URL)
      )
      assert_equal(
        "#{DevSession::DEFAULT_PORTAL_BASE_URL}/2026-06-06-demo/",
        environment.fetch(DevSession::ENV_PORTAL_URL)
      )
      assert_equal(
        '/run/current-system/sw/bin/workspace-portal',
        environment.fetch(DevSession::ENV_PORTAL_COMMAND)
      )
    end
  end

  def test_deployment_runtime_flags_are_accepted
    with_workspace do |workspace|
      contract = JSON.parse(
        File.read(File.expand_path('../../portal/internal/session/runtime-contract.json', __dir__))
      )
      values = {
        '--workspace' => workspace,
        '--host-profile' => File.join(workspace, 'profile'),
        '--expected-host-generation' => File.join(workspace, 'generation'),
        '--authority-dir' => File.join(workspace, 'authority'),
        '--tmux-socket' => File.join(workspace, 'tmux.sock'),
        '--codex-command' => '/bin/true',
        '--codex-socket' => File.join(workspace, 'codex.sock'),
        '--codex-version' => 'test-version',
        '--portal-command' => '/bin/true',
        '--portal-base-url' => 'https://workspace.example.test',
        '--cluster-provider' => "alpha=#{RbConfig.ruby}",
        '--transition-lock' => File.join(workspace, 'transition.lock')
      }
      FileUtils.mkdir_p(values.fetch('--expected-host-generation'))
      File.write(values.fetch('--transition-lock'), '')
      File.symlink(
        values.fetch('--expected-host-generation'), values.fetch('--host-profile')
      )
      values['--expected-host-profile-token'] = profile_link_token(
        values.fetch('--host-profile')
      )
      arguments = contract.fetch('devSessionFlags').flat_map do |option|
        option == '--require-runtime' ? [option] : [option, values.fetch(option)]
      end
      out = StringIO.new
      err = StringIO.new
      status = DevSession::CLI.new(arguments + ['validate'], out:, err:).run
      assert_equal(0, status, err.string)
    end
  end

  def test_global_option_separator_seals_the_deployment_runtime
    with_workspace do |workspace|
      fixed_workspace = File.join(workspace, 'fixed')
      FileUtils.mkdir_p(fixed_workspace)
      arguments = [
        '--require-runtime',
        '--workspace', fixed_workspace,
        '--authority-dir', File.join(workspace, 'authority'),
        '--tmux-socket', File.join(workspace, 'tmux.sock'),
        '--codex-command', '/bin/true',
        '--codex-socket', File.join(workspace, 'codex.sock'),
        '--codex-version', 'test-version',
        '--portal-command', '/bin/true',
        '--portal-base-url', 'https://workspace.example.test',
        '--'
      ]

      out = StringIO.new
      err = StringIO.new
      status = DevSession::CLI.new(arguments + ['--help'], out:, err:).run
      assert_equal(0, status, err.string)
      assert_includes(out.string, 'Usage:')

      %w[--workspace --workspace=/tmp/caller].each do |override|
        caller_arguments = override == '--workspace' ? [override, '/tmp/caller'] : [override]
        out = StringIO.new
        err = StringIO.new
        status = DevSession::CLI.new(
          arguments + caller_arguments + ['validate'], out:, err:
        ).run
        assert_equal(1, status)
        assert_includes(err.string, "unknown command: #{override}")
      end
    end
  end

  def test_resolved_session_url_is_not_reused_as_the_portal_base
    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      FileUtils.mkdir_p(File.join(workspace, 'work', slug))
      out = StringIO.new
      runner = DevSession::Runner.new(
        workspace:,
        tmux: NullTmux.new,
        out:,
        err: StringIO.new,
        env: {
          DevSession::ENV_PORTAL_BASE_URL => 'https://workspace.example.test',
          DevSession::ENV_PORTAL_URL => "https://workspace.example.test/#{slug}/"
        }
      )

      assert_equal(
        "https://workspace.example.test/#{slug}/",
        runner.url(slug, as_is: true)
      )
      assert_equal("https://workspace.example.test/#{slug}/\n", out.string)
    end
  end

  def test_absolute_tmux_socket_ignores_tmux_tmpdir_and_is_persisted
    skip 'tmux cannot run in this environment' unless tmux_test_available?

    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      Dir.mktmpdir('dev-session-socket') do |socket_directory|
        socket = File.join(socket_directory, 'tmux.sock')
        authority_dir = File.join(socket_directory, 'authority')
        former_tmpdir = ENV['TMUX_TMPDIR']
        ENV['TMUX_TMPDIR'] = File.join(socket_directory, 'ignored')
        begin
          runner = DevSession::Runner.new(
            workspace:,
            tmux_socket: socket,
            authority_dir:,
            out: StringIO.new,
            err: StringIO.new,
            today: TODAY,
            env: {}
          )
          runner.start(slug, as_is: true, new: false, attach: false, run_codex: false)

          authority_lock = File.join(authority_dir, "#{slug}.lock")
          authority = JSON.parse(File.read(File.join(authority_dir, "#{slug}.json")))
          assert_match(/\A[0-9a-f]{64}\z/, authority.fetch('tmux_identity'))
          assert(File.file?(authority_lock))
          assert_equal(0o600, File.stat(authority_lock).mode & 0o777)
          _stdout, _stderr, status = Open3.capture3(
            { 'TMUX_TMPDIR' => File.join(socket_directory, 'elsewhere') },
            'tmux', '-S', socket, 'has-session', '-t', "=#{slug}:"
          )
          assert(status.success?, 'explicit tmux socket did not survive TMUX_TMPDIR drift')

          out = StringIO.new
          ordinary_runner = DevSession::Runner.new(
            workspace:,
            authority_dir:,
            out:,
            err: StringIO.new,
            today: TODAY,
            env: {}
          )
          ordinary_runner.list(slug, as_is: true)
          assert_includes(out.string, 'managed')

          mismatch = DevSession::Runner.new(
            workspace:,
            tmux_socket: File.join(socket_directory, 'other.sock'),
            authority_dir:,
            out: StringIO.new,
            err: StringIO.new,
            today: TODAY,
            env: {}
          )
          error = assert_raises(DevSession::Error) do
            mismatch.list(slug, as_is: true)
          end
          assert_includes(error.message, 'does not match trusted session authority')

          ordinary_runner.stop(slug, as_is: true)
          refute(tmux_session_exists?(socket, slug))
          refute(File.exist?(File.join(authority_dir, "#{slug}.json")))
        ensure
          Open3.capture3('tmux', '-S', socket, 'kill-server')
          former_tmpdir.nil? ? ENV.delete('TMUX_TMPDIR') : ENV['TMUX_TMPDIR'] = former_tmpdir
        end
      end
    end
  end

  def test_cross_server_attach_unsets_tmux_instead_of_switching_the_other_server
    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      target = ManagedTmux.new(
        slug,
        workspace:,
        socket_path: '/run/dev-workspace-tmux/tmux.sock'
      )
      calls = []
      runner = DevSession::Runner.new(
        workspace:,
        tmux: target,
        process_exec: ->(environment, argv) { calls << [environment, argv] },
        out: StringIO.new,
        err: StringIO.new,
        today: TODAY,
        env: {
          'TMUX' => '/tmp/tmux-1000/default,123,0',
          'TMUX_PANE' => '%1'
        }
      )
      runner.ensure_tracking_files(slug)

      runner.attach(slug, as_is: true)

      assert_equal(1, calls.length)
      assert_equal({'TMUX' => nil, 'TMUX_PANE' => nil}, calls[0][0])
      assert_equal(
        ['tmux', 'attach-session', '-t', '$managed:'],
        calls[0][1]
      )
    end
  end

  def test_exact_slug_attach_from_a_normal_shell_uses_the_target_tmux_server
    with_workspace do |workspace|
      slug = '2026-06-06-demo'
      target = ManagedTmux.new(
        slug,
        workspace:,
        socket_path: '/run/dev-workspace-tmux/tmux.sock'
      )
      calls = []
      runner = DevSession::Runner.new(
        workspace:,
        tmux: target,
        process_exec: ->(environment, argv) { calls << [environment, argv] },
        out: StringIO.new,
        err: StringIO.new,
        today: TODAY,
        env: {}
      )
      runner.ensure_tracking_files(slug)

      runner.attach(slug, as_is: false)

      assert_equal(1, calls.length)
      assert_equal({}, calls[0][0])
      assert_equal(
        ['tmux', 'attach-session', '-t', '$managed:'],
        calls[0][1]
      )
    end
  end

  def test_managed_attach_ruby_dispatch_preserves_descriptors_and_status
    with_managed_attach_fixture do |fixture|
      env = fixture.fetch(:env).merge('ATTACH_EXIT' => '37')
      status, output = run_managed_attach_fixture(fixture, ['demo'], env:)
      assert_equal(37, status.exitstatus, output)
      evidence = JSON.parse(File.read(fixture.fetch(:evidence)))
      assert_equal(%w[snajpagent-runtime attach-lead], evidence.fetch('command'))
      assert_equal({
        '--workspace' => fixture.fetch(:workspace), '--workspace-name' => 'fixture',
        '--workspace-registry' => fixture.fetch(:registry), '--authority-dir' => fixture.fetch(:authority),
        '--user-state-root' => fixture.fetch(:state), '--package-root' => fixture.fetch(:package),
        '--host-profile' => fixture.fetch(:profile), '--transition-lock' => fixture.fetch(:lock),
        '--expected-profile-identity' => JSON.generate(DevSession::CommunicationInvocation.profile_identity(fixture.fetch(:profile))),
        '--slug' => fixture.fetch(:slug), '--session-incarnation' => fixture.fetch(:incarnation)
      }, evidence.fetch('options'))
      assert_equal([true, true, true], evidence.fetch('tty'))
      assert(evidence.fetch('same_lock'))
      assert(evidence.fetch('shared_lock'))
      assert(evidence.fetch('excludes_writer'))

      File.unlink(fixture.fetch(:evidence))
      status, output = run_managed_attach_fixture(fixture, ['--as-is', fixture.fetch(:slug)], from_host: false)
      assert_equal(0, status.exitstatus, output)
      evidence = JSON.parse(File.read(fixture.fetch(:evidence)))
      refute(evidence.fetch('extra_inherited'))
      assert(evidence.fetch('shared_lock'))
      File.open(fixture.fetch(:lock), File::RDWR) do |probe|
        assert(probe.flock(File::LOCK_EX | File::LOCK_NB), 'helper leaked the shared transition lock')
      end
    end
  end

  def test_managed_attach_ruby_dispatch_preserves_new_fork_and_plan_shapes
    with_managed_attach_fixture do |fixture|
      receipt_path, manifest_path, slug = fixture.values_at(:receipt, :manifest, :slug)
      receipt = JSON.parse(File.read(receipt_path))
      manifest = YAML.safe_load_file(manifest_path)
      ready = manifest.fetch('creation')
      [
        [6, {'kind' => 'new'}, ready, nil],
        [7, {'kind' => 'fork', 'fork' => { 'sourceSlug' => 'source' }}, {'state' => 'ready'}, 'source'],
        [8, {'kind' => 'plan', 'plan' => {}, 'initialInput' => {}}, ready, nil]
      ].each do |schema, request, creation, source|
        receipt['schema'] = schema
        receipt['request'] = request.merge('backend' => 'snajpagent', 'slug' => slug)
        File.write(receipt_path, JSON.generate(receipt))
        manifest['creation'] = creation
        source ? manifest['forked_from'] = source : manifest.delete('forked_from')
        File.write(manifest_path, YAML.dump(manifest))
        status, output = run_managed_attach_fixture(fixture, ['--as-is', '--member', 'lead', slug])
        assert_equal(0, status.exitstatus, output)
        evidence = JSON.parse(File.read(fixture.fetch(:evidence)))
        assert_equal('lead', evidence.fetch('options').fetch('--member'))
        File.unlink(fixture.fetch(:evidence))
      end
      receipt['request']['kind'] = 'fork'
      File.write(receipt_path, JSON.generate(receipt))
      status, output = run_managed_attach_fixture(fixture, ['--as-is', slug])
      assert_equal(1, status.exitstatus, output)
      refute_path_exists(fixture.fetch(:evidence))
    end
  end

  def test_managed_attach_ruby_dispatch_requires_valid_full_new_evidence
    with_managed_attach_fixture do |fixture|
      receipt_path, binding_path, slug = fixture.values_at(:receipt, :binding, :slug)
      receipt = JSON.parse(File.read(receipt_path))
      binding = JSON.parse(File.read(binding_path))
      binding['revision'] = 5
      binding.fetch('conversations') << {
        'address' => 'reviewer0', 'incarnation' => '1' * 64, 'state' => 'ready', 'native_id' => '2' * 32
      }
      File.write(binding_path, JSON.generate(binding))

      request = receipt.fetch('request').merge(
        'initialInput' => {'text' => 'Fixture input'},
        'team' => {
          'preset' => {'id' => 'delegated', 'catalogDigest' => 'a' * 64, 'teamDigest' => 'b' * 64,
                       'members' => [{'address' => 'reviewer0'}]},
          'addIds' => ['11111111-1111-4111-8111-111111111111'], 'leadContextSha256' => 'c' * 64
        }
      )
      identity = receipt.fetch('snajpagent').merge('ircControlVersion' => 2)
      receipt.merge!('schema' => 9, 'request' => request, 'snajpagent' => identity)
      File.write(receipt_path, JSON.generate(receipt))

      [nil, 'reviewer0'].each do |member|
        args = ['--as-is', slug]
        args += ['--member', member] if member
        status, output = run_managed_attach_fixture(fixture, args)
        assert_equal(0, status.exitstatus, output)
        evidence = JSON.parse(File.read(fixture.fetch(:evidence)))
        assert_equal(%w[snajpagent-runtime attach-lead], evidence.fetch('command'))
        assert_equal(member.to_s, evidence.fetch('options')['--member'].to_s)
        assert(evidence.fetch('same_lock'))
        assert(evidence.fetch('shared_lock'))
        File.unlink(fixture.fetch(:evidence))
      end

      [
        receipt.merge('schema' => 10),
        receipt.merge('request' => request.reject { |key, _| key == 'team' }),
        receipt.merge('snajpagent' => identity.merge('ircControlVersion' => 1))
      ].each do |invalid|
        File.write(receipt_path, JSON.generate(invalid))
        status, output = run_managed_attach_fixture(fixture, ['--as-is', slug, '--member', 'reviewer0'])
        assert_equal(1, status.exitstatus, output)
        assert_includes(output, 'attach evidence is unavailable or conflicting')
        refute_path_exists(fixture.fetch(:evidence))
      end
    end
  end

  def test_managed_attach_ruby_dispatch_binds_whole_fork_to_exact_seats
    with_managed_attach_fixture do |fixture|
      receipt_path, manifest_path, binding_path, slug = fixture.values_at(:receipt, :manifest, :binding, :slug)
      receipt = JSON.parse(File.read(receipt_path))
      binding = JSON.parse(File.read(binding_path))
      manifest = YAML.safe_load_file(manifest_path)
      manifest.merge!('creation' => {'state' => 'ready'}, 'forked_from' => 'source')
      File.write(manifest_path, YAML.dump(manifest))

      role = lambda do |address, child, parent, rows|
        seed = {'address' => address, 'child' => child, 'source' => parent, 'operation' => 'a' * 32,
                'watermark' => {'seq' => 4, 'end' => 128, 'sha256' => 'b' * 64}, 'rows' => rows}
        {'seed' => seed, 'ref' => seed.reject { |key, _| key == 'rows' }.merge('bytes' => 300, 'sha256' => 'c' * 64)}
      end
      lead = role.call('lead', 'd' * 32, 'e' * 32, [{'role' => 'user', 'text' => 'synthetic lead'}])
      peer = role.call('reviewer0', '2' * 32, '3' * 32, [])
      whole = {'sourceSlug' => 'source', 'roles' => [lead]}
      request = receipt.fetch('request').merge('kind' => 'fork', 'wholeFork' => whole)
      receipt.merge!('schema' => 10, 'request' => request)
      File.write(receipt_path, JSON.generate(receipt))
      args = ['--as-is', slug]
      status, output = run_managed_attach_fixture(fixture, args)
      assert_equal(0, status.exitstatus, output)
      File.unlink(fixture.fetch(:evidence))

      direct = request.merge('hostProvider' => 'openai', 'profile' => 'codex')
      identity = receipt.fetch('snajpagent').merge('ircControlVersion' => 1, 'nativeDirect' => true)
      File.write(receipt_path, JSON.generate(receipt.merge('request' => direct, 'snajpagent' => identity)))
      status, output = run_managed_attach_fixture(fixture, args)
      assert_equal(0, status.exitstatus, output)
      File.unlink(fixture.fetch(:evidence))
      [
        [request, identity],
        [direct, identity.reject { |key, _| key == 'nativeDirect' }],
        [direct, identity.merge('ircControlVersion' => 2)]
      ].each do |wrong_request, wrong_identity|
        File.write(receipt_path, JSON.generate(receipt.merge('request' => wrong_request, 'snajpagent' => wrong_identity)))
        status, output = run_managed_attach_fixture(fixture, args)
        assert_equal(1, status.exitstatus, output)
        refute_path_exists(fixture.fetch(:evidence))
      end

      whole.merge!('roles' => [lead, peer], 'sourceRosterSha256' => 'f' * 64)
      request['team'] = {
        'preset' => {'id' => 'delegated', 'catalogDigest' => 'a' * 64, 'teamDigest' => 'b' * 64,
                     'members' => [{'address' => 'reviewer0'}]},
        'addIds' => ['11111111-1111-4111-8111-111111111111'], 'leadContextSha256' => 'c' * 64
      }
      receipt.fetch('snajpagent')['ircControlVersion'] = 2
      binding['revision'] = 5
      binding.fetch('conversations') << {
        'address' => 'reviewer0', 'incarnation' => '1' * 64, 'state' => 'ready', 'native_id' => '2' * 32
      }
      File.write(binding_path, JSON.generate(binding))
      File.write(receipt_path, JSON.generate(receipt))
      status, output = run_managed_attach_fixture(fixture, args + ['--member', 'reviewer0'])
      assert_equal(0, status.exitstatus, output)
      evidence = JSON.parse(File.read(fixture.fetch(:evidence)))
      assert_equal('reviewer0', evidence.fetch('options').fetch('--member'))
      File.unlink(fixture.fetch(:evidence))
      status, output = run_managed_attach_fixture(fixture, args + ['--member', 'implementer0'])
      assert_equal(1, status.exitstatus, output)
      refute_path_exists(fixture.fetch(:evidence))

      [
        request.merge('initialInput' => {}),
        request.merge('wholeFork' => whole.merge('sourceSlug' => 'other')),
        request.merge('wholeFork' => whole.merge('roles' => [peer, lead])),
        request.merge('wholeFork' => whole.merge('roles' => [lead, peer.merge('seed' => lead.fetch('seed'))])),
        request.merge('wholeFork' => whole.merge('roles' => [lead]))
      ].each do |invalid|
        File.write(receipt_path, JSON.generate(receipt.merge('request' => invalid)))
        status, output = run_managed_attach_fixture(fixture, args + ['--member', 'reviewer0'])
        assert_equal(1, status.exitstatus, output)
        refute_path_exists(fixture.fetch(:evidence))
      end
    end
  end

  def test_managed_attach_ruby_dispatch_refuses_ambiguous_disabled_and_unavailable_targets
    with_managed_attach_fixture do |fixture|
      workspace, slug, marker = fixture.values_at(:workspace, :slug, :marker)
      other = File.join(workspace, 'work', '2026-12-10-demo')
      Dir.mkdir(other)
      status, output = run_managed_attach_fixture(fixture, ['demo'])
      assert_equal(1, status.exitstatus, output)
      assert_includes(output, 'ambiguous')
      Dir.rmdir(other)
      [['demo', 'foreign'], ['--backend', 'snajpagent', 'demo']].each do |args|
        status, output = run_managed_attach_fixture(fixture, args)
        assert_equal(1, status.exitstatus, output)
      end
      refute(File.exist?(fixture.fetch(:evidence)))

      marker_bytes = File.read(marker)
      [nil, '{"schema":1,"terminal_fd_contract":true}', '{"schema":1,"terminal_fd_contract":1.0}',
       '{"schema":1,"terminal_fd_contract":1,"terminal_fd_contract":1}',
       '{"schema":1,"terminal_fd_contract":1,"unknown":0}'].each do |contents|
        File.unlink(marker) if File.exist?(marker)
        File.write(marker, contents) if contents
        status, output = run_managed_attach_fixture(fixture, ['--as-is', slug])
        assert_equal(1, status.exitstatus, output)
        assert_includes(output, 'selected package does not support managed snajpagent attach')
        refute(File.exist?(fixture.fetch(:evidence)))
      end
      File.write(marker, marker_bytes)
      status, output = run_managed_attach_fixture(fixture, [slug], tty: false)
      assert_equal(1, status.exitstatus, output)
      assert_includes(output, 'installed workspace and terminal')

      receipt, binding, manifest, continuation = fixture.values_at(:receipt, :binding, :manifest, :continuation)
      [receipt, binding, manifest, continuation].each do |path|
        File.rename(path, path + '.parked')
        status, output = run_managed_attach_fixture(fixture, ['--as-is', slug])
        assert_equal(1, status.exitstatus, output)
        assert_includes(output, 'attach evidence is unavailable or conflicting')
        refute(File.exist?(fixture.fetch(:evidence)))
        File.rename(path + '.parked', path)
      end
      ready_binding = File.read(binding)
      creating_binding = JSON.parse(ready_binding)
      creating_binding.merge!('revision' => 2, 'state' => 'creating')
      creating_binding.fetch('conversations').first['state'] = 'creating'
      File.write(binding, JSON.generate(creating_binding))
      status, output = run_managed_attach_fixture(fixture, [slug])
      assert_equal(1, status.exitstatus, output)
      assert_includes(output, 'attach evidence is unavailable or conflicting')
      File.write(binding, ready_binding)

      legacy_authority = File.join(fixture.fetch(:authority), "#{slug}.json")
      File.write(legacy_authority, '{}', perm: 0o600)
      status, output = run_managed_attach_fixture(fixture, [slug])
      assert_equal(1, status.exitstatus, output)
      assert_includes(output, 'attach evidence is unavailable or conflicting')
      File.unlink(legacy_authority)
      refute(File.exist?(fixture.fetch(:evidence)))
      assert_empty(File.readlines(fixture.fetch(:tmux_log)).reject { |line| line.include?('list-sessions') })
    end
  end

  def test_managed_attach_ruby_dispatch_keeps_ordinary_provider_admission
    with_managed_attach_fixture do |fixture|
      state = fixture.fetch(:state)
      provider = File.join(state, 'providers', 'fixture', 'state.json')
      FileUtils.mkdir_p(File.dirname(provider))
      File.write(provider, JSON.generate('schema' => 1, 'workspace' => 'fixture',
        'root' => fixture.fetch(:workspace), 'socket' => File.join(File.dirname(fixture.fetch(:authority)), 'app-server.sock'),
        'operation' => {'phase' => 'applying'}), perm: 0o600)
      status, output = run_managed_attach_fixture(fixture, ['demo'])
      assert_equal(0, status.exitstatus, output)
      File.unlink(fixture.fetch(:evidence))

      File.unlink(*fixture.values_at(:receipt, :binding, :manifest, :continuation))
      status, output = run_managed_attach_fixture(fixture, [fixture.fetch(:slug)])
      assert_equal(1, status.exitstatus, output)
      assert_includes(output, 'workspace provider transition is reserved')
      refute(File.exist?(fixture.fetch(:evidence)))
    end
  end

  private

  def with_managed_attach_fixture
    with_workspace do |workspace|
      source = File.expand_path('../..', __dir__)
      package, state, runtime = %w[package private-state runtime].map { |area| File.join(workspace, area) }
      authority = File.join(runtime, 'fixture', 'authority')
      FileUtils.mkdir_p(authority, mode: 0o700)
      FileUtils.mkdir_p(package)
      FileUtils.cp_r(File.join(source, 'libexec'), package)
      private_libexec = File.join(package, 'libexec', 'workspace-portal')
      FileUtils.mkdir_p(private_libexec)
      Dir.glob(File.join(package, 'libexec', '*.rb')).each do |path|
        File.symlink(path, File.join(private_libexec, File.basename(path)))
      end
      private_command = File.join(private_libexec, 'dev-session')
      File.write(private_command, File.read(File.join(source, 'libexec/dev-session')).sub(/\A[^\n]+/, "#!#{RbConfig.ruby}"), perm: 0o755)
      runtime_contract = File.join(package, 'share', 'workspace-portal', 'runtime-contract.json')
      marker = File.join(package, 'share', 'dev-workspace', 'snajpagent-terminal-attach.json')
      FileUtils.mkdir_p(File.dirname(runtime_contract))
      FileUtils.mkdir_p(File.dirname(marker))
      FileUtils.cp(File.join(source, 'portal/internal/session/runtime-contract.json'), runtime_contract)
      FileUtils.cp(File.join(source, 'nix/empty-extensions.json'), File.join(File.dirname(marker), 'extensions.json'))
      File.write(marker, '{"schema":1,"terminal_fd_contract":1}')
      bin = File.join(package, 'bin')
      FileUtils.mkdir_p(bin)
      codex, fake_tmux, helper = %w[codex tmux workspace-portal].map { |name| File.join(bin, name) }
      File.write(codex, "#!#{RbConfig.ruby}\nputs 'codex-cli 1.2.3'\n", perm: 0o755)
      File.write(fake_tmux, <<~RUBY, perm: 0o755)
        #!#{RbConfig.ruby}
        File.open(ENV.fetch('ATTACH_TMUX_LOG'), 'a') { |file| file.puts(ARGV.join(' ')) }
        exit 1
      RUBY
      File.write(helper, "#!#{RbConfig.ruby}\n" + <<~'RUBY', perm: 0o755)
        require 'json'
        options = ARGV.drop(2).each_slice(2).to_h
        lock_path = options.fetch('--transition-lock')
        lock = File.for_fd(4, autoclose: false)
        expected = File.stat(lock_path)
        probe = File.open(lock_path, File::RDWR)
        File.write(ENV.fetch('ATTACH_EVIDENCE'), JSON.generate(
          'command' => ARGV.take(2), 'options' => options, 'tty' => [$stdin, $stdout, $stderr].map(&:tty?),
          'same_lock' => [lock.stat.dev, lock.stat.ino] == [expected.dev, expected.ino],
          'shared_lock' => File.binread('/proc/self/fdinfo/4').match?(/^lock:.*FLOCK\s+ADVISORY\s+READ\s/),
          'excludes_writer' => !probe.flock(File::LOCK_EX | File::LOCK_NB),
          'extra_inherited' => File.symlink?('/proc/self/fd/19')
        ))
        exit Integer(ENV.fetch('ATTACH_EXIT', '0'))
      RUBY
      FileUtils.mkdir_p(state, mode: 0o700)
      profile, lock = %w[profile transition.lock].map { |name| File.join(state, name) }
      File.symlink(package, profile)
      File.write(lock, '', perm: 0o600)
      registry = File.join(workspace, 'registry.json')
      File.write(registry, JSON.generate('schema' => 1, 'workspaces' => [
        {'name' => 'fixture', 'root' => workspace, 'hostname' => 'fixture.invalid', 'aliases' => []}
      ]), perm: 0o600)
      slug, incarnation, receipt_id = '2026-12-11-demo', 'a' * 64, 'b' * 64
      receipt, = WorkspaceSessionBackends.creation_paths(state, workspace, slug)
      workspace_key = File.basename(File.dirname(File.dirname(receipt)))
      binding = File.join(WorkspaceSessionBackends.binding_directory(state, workspace), "#{slug}.json")
      continuation = File.join(state, 'snajpagent', workspace_key, 'creation', "#{slug}.json")
      manifest = File.join(workspace, 'work', slug, 'portal.yml')
      records = {
        receipt => JSON.generate('schema' => 6, 'workspace' => workspace, 'receiptId' => receipt_id,
          'request' => {'kind' => 'new', 'backend' => 'snajpagent', 'slug' => slug},
          'snajpagent' => {'sessionIncarnation' => incarnation}),
        binding => JSON.generate('schema' => 1, 'backend' => 'snajpagent', 'backend_contract' => 1, 'workspace' => workspace,
          'slug' => slug, 'session_incarnation' => incarnation, 'creation_receipt_id' => receipt_id, 'revision' => 3, 'state' => 'ready',
          'conversations' => [{'address' => 'lead', 'incarnation' => 'c' * 64, 'state' => 'ready', 'native_id' => 'd' * 32}]),
        continuation => '{}',
        manifest => YAML.dump('schema' => 8, 'slug' => slug, 'backend' => {'kind' => 'snajpagent', 'contract' => 1, 'session_incarnation' => incarnation},
          'creation' => {'state' => 'ready', 'goal_sha256' => 'e' * 64, 'initial_goal_sent' => true}, 'repositories' => [], 'artifacts' => [])
      }
      records.each do |path, data|
        FileUtils.mkdir_p(File.dirname(path), mode: 0o700)
        File.write(path, data, perm: 0o600)
      end
      evidence, tmux_log = %w[attach-evidence tmux-log].map { |name| File.join(workspace, name) }
      File.write(tmux_log, '')
      env = {'DEV_WORKSPACE_HOST_MODE' => 'dev-session', 'DEV_WORKSPACES_CONFIG' => File.basename(registry),
        'DEV_WORKSPACES_STATE' => state, 'DEV_WORKSPACES_RUNTIME_DIR' => runtime, 'DEV_WORKSPACES_PROFILE' => profile,
        'DEV_WORKSPACES_SYSTEM_CODEX' => codex, 'DEV_WORKSPACE_NAME' => nil, 'DEV_WORKSPACES_EXTENSION_CATALOG' => nil,
        'ATTACH_EVIDENCE' => evidence, 'ATTACH_TMUX_LOG' => tmux_log,
        'PATH' => [bin, ENV.fetch('PATH')].join(File::PATH_SEPARATOR), 'TMUX' => nil, 'TMUX_PANE' => nil}
      yield({workspace:, package:, state:, authority:, profile:, lock:, registry:, slug:, incarnation:,
             marker:, manifest:, binding:, receipt:, continuation:, evidence:, tmux_log:, private_command:, env:})
    end
  end

  def run_managed_attach_fixture(fixture, args, env: fixture.fetch(:env), from_host: true, tty: true)
    if from_host
      command = [File.join(fixture.fetch(:package), 'libexec', 'workspace-host'), '--workspace', 'fixture', 'attach', *args]
    else
      profile = fixture.fetch(:profile)
      command = [fixture.fetch(:private_command), '--workspace', fixture.fetch(:workspace), '--authority-dir', fixture.fetch(:authority),
        '--host-profile', profile, '--expected-host-generation', fixture.fetch(:package),
        '--expected-host-profile-token', profile_link_token(profile), '--transition-lock', fixture.fetch(:lock), '--', 'attach', *args]
      env = env.merge('DEV_WORKSPACE_NAME' => 'fixture', 'DEV_WORKSPACES_CONFIG' => fixture.fetch(:registry))
    end
    return Open3.capture3(env, RbConfig.ruby, *command, chdir: fixture.fetch(:workspace)).then { |out, err, status| [status, out + err] } unless tty

    PTY.open do |reader, terminal|
      File.open(fixture.fetch(:registry)) do |extra|
        child = Process.spawn(env, RbConfig.ruby, *command, chdir: fixture.fetch(:workspace),
          in: terminal, out: terminal, err: terminal, 19 => extra, close_others: true)
        terminal.close
        _, status = Timeout.timeout(5) { Process.waitpid2(child) }
        child = nil
        output = reader.read_nonblock(16_384, exception: false)
        return [status, output.is_a?(String) ? output : '']
      rescue Errno::EIO
        return [status, '']
      ensure
        if child
          Process.kill('KILL', child) rescue Errno::ESRCH
          Process.waitpid(child)
        end
      end
    end
  end
end
