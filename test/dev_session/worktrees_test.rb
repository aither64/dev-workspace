# frozen_string_literal: true

require_relative '../support/dev_session_test_case'
require_relative '../support/pi_creation_fixture'

class DevSessionTest < Minitest::Test
  include PiCreationFixture

  def test_managed_worktree_commands_keep_ready_tracking_and_repository_base
    with_workspace do |workspace|
      slug = '2026-06-06-managed'
      create_bare_repo(workspace, 'sample')
      authority = File.join(workspace, 'authority')
      FileUtils.mkdir_p(authority, mode: 0o700)
      runtime_lock = File.join(authority, "#{slug}.lock")
      File.write(runtime_lock, '', perm: 0o600)
      package = File.join(workspace, 'candidate')
      profile = File.join(workspace, 'profile')
      FileUtils.mkdir_p(File.join(package, 'bin'))
      File.symlink(package, profile)
      proof_log = File.join(workspace, 'admission')
      held_path = File.join(workspace, 'held')
      comparison_refusal = File.join(workspace, 'comparison-refusal')
      manifest_path = File.join(workspace, 'work', slug, 'portal.yml')
      change_tracking = File.join(workspace, 'change-tracking')
      registry = File.join(workspace, 'registry.json')
      helper = File.join(package, 'bin', 'workspace-portal')
      File.write(helper, <<~RUBY, perm: 0o700)
        #!#{RbConfig.ruby}
        require 'json'
        action = ARGV.fetch(2)
        abort unless ARGV.take(2) == %w[snajpagent-runtime worktree]
        abort unless File.for_fd(Integer(ARGV.fetch(ARGV.index('--transition-fd') + 1)), autoclose: false).stat.file?
        fd = Integer(ARGV.fetch(ARGV.index('--runtime-fd') + 1))
        abort unless File.read("/proc/self/fdinfo/#{'#{fd}'}").split.each_cons(3).include?(%w[FLOCK ADVISORY WRITE])
        abort 'private helper detail' if File.exist?(#{held_path.inspect})
        abort unless ARGV.fetch(ARGV.index('--registry') + 1) == #{registry.inspect}
        if File.exist?(#{change_tracking.inspect})
          File.open(#{manifest_path.inspect}, 'a') { |file| file.puts '# concurrent tracking update' }
        end
        File.open(#{proof_log.inspect}, 'a') { |file| file.puts(action) }
        if action != 'check' && File.exist?(#{comparison_refusal.inspect})
          abort File.binread(#{comparison_refusal.inspect})
        end
        case action
        when 'check' then puts 'ready'
        when 'show-comparison'
          abort unless ARGV.drop(ARGV.index('--') + 1) == %w[--name sample]
          puts JSON.generate('pair' => {'base' => 'abc', 'head' => 'def', 'baseLabel' => 'fallback', 'warning' => 'check base'})
        when 'capture-comparison' then puts '{}'
        when 'review-base' then puts JSON.generate('base' => '')
        else abort
        end
      RUBY

      out = StringIO.new
      runner = runner_for(workspace, authority_dir: authority, out:,
        env: {'DEV_WORKSPACE_NAME' => 'example', 'DEV_WORKSPACES_CONFIG' => registry})
      runner.ensure_tracking_files(slug)
      FileUtils.mkdir_p(File.join(workspace, 'worktrees', slug))
      tracking = File.join(workspace, 'work', slug)
      manifest = {
        'schema' => 8, 'slug' => slug,
        'creation' => { 'state' => 'ready', 'initial_goal_sent' => true, 'goal_sha256' => 'b' * 64 },
        'backend' => { 'kind' => 'snajpagent', 'contract' => 1, 'session_incarnation' => 'a' * 64 },
        'repositories' => [], 'artifacts' => [{ 'name' => 'Report', 'path' => 'report.md' }]
      }
      File.write(manifest_path, YAML.dump(manifest))
      before = %w[plan.md state.md].map { |file| File.binread(File.join(tracking, file)) }
      add = ->(base) { runner.worktree_add(slug, 'sample', as_is: true, name: nil, branch: nil, base:, fetch: false) }
      error = assert_raises(DevSession::Error) { add.call('master') }
      assert_equal('Use the workspace dev-session launcher for managed worktree commands.', error.message)
      refute_path_exists(File.join(workspace, 'worktrees', slug, 'sample'))

      transition_path = File.join(workspace, 'transition.lock')
      File.open(transition_path, File::RDWR | File::CREAT, 0o600) do |transition|
        transition.flock(File::LOCK_SH)
        invocation = DevSession::CommunicationInvocation.new(file: transition, path: transition_path, package:, profile:)
        [nil, '/wrong-registry'].each do |selected|
          unqualified = runner_for(workspace, authority_dir: authority,
            env: {'DEV_WORKSPACE_NAME' => 'example', 'DEV_WORKSPACES_CONFIG' => selected})
          unqualified.with_communication_invocation(invocation) do
            error = assert_raises(DevSession::Error) do
              unqualified.worktree_add(slug, 'sample', as_is: true, name: nil, branch: nil, base: 'master', fetch: false)
            end
            expected = selected ? 'Could not verify the managed session for this worktree command.' :
              'The workspace registry is unavailable for managed worktree commands.'
            assert_equal(expected, error.message)
          end
        end
        runner.with_communication_invocation(invocation) do
          File.unlink(runtime_lock)
          error = assert_raises(DevSession::Error) { add.call('master') }
          assert_equal('The managed session runtime lock is unavailable.', error.message)
          refute_path_exists(runtime_lock)
          File.write(runtime_lock, '', perm: 0o600)

          original = File.binread(manifest_path)
          File.write(change_tracking, '')
          error = assert_raises(DevSession::Error) { add.call('master') }
          assert_equal('Session tracking changed during the worktree check.', error.message)
          assert_equal(original + "# concurrent tracking update\n", File.binread(manifest_path))
          refute_path_exists(File.join(workspace, 'worktrees', slug, 'sample'))
          File.unlink(change_tracking)
          File.binwrite(manifest_path, original)

          repository = File.join(workspace, 'repos', 'sample.git')
          master = git_capture_success('git', "--git-dir=#{repository}", 'rev-parse', 'master').strip
          identity = ['-c', 'user.name=Test User', '-c', 'user.email=test@example.invalid']
          tagged_commit = git_capture_success('git', "--git-dir=#{repository}", *identity, 'commit-tree',
                                              "#{master}^{tree}", '-p', master, '-m', 'Tagged branch base').strip
          tag = 'refs/tags/branch-base'
          assert_git_success('git', "--git-dir=#{repository}", *identity, 'tag', '-a', 'branch-base', '-m', 'Branch base', tagged_commit)
          tag_object = git_capture_success('git', "--git-dir=#{repository}", 'rev-parse', tag).strip
          refute_equal(master, tagged_commit)
          refute_equal(tag_object, tagged_commit)

          other = File.join(workspace, 'repos', 'other.git')
          create_bare_repo(workspace, 'other')
          other_path = File.join(workspace, 'worktrees', slug, 'other')
          assert_git_success('git', "--git-dir=#{other}", 'worktree', 'add', '-b', 'unregistered-sibling', other_path, 'master')
          unrelated_path = File.join(workspace, 'worktrees', slug, 'unrelated')
          assert_git_success('git', "--git-dir=#{other}", 'worktree', 'add', '-b', 'unrelated', unrelated_path, 'master')
          sibling_head = git_capture_success('git', '-C', other_path, 'rev-parse', 'HEAD')
          blocker = manifest.merge('repositories' => [
            {'name' => 'other', 'project' => 'other', 'branch' => 'different-registered-branch', 'default_branch' => 'master'}
          ])
          File.write(manifest_path, YAML.dump(blocker))
          add.call(tag)
          added = YAML.safe_load_file(manifest_path)
          assert_equal(blocker, added.merge('repositories' => added.fetch('repositories').reject { |item| item['name'] == 'sample' }))
          assert_equal(tagged_commit, added.fetch('repositories').find { |item| item['name'] == 'sample' }.fetch('initial_base_sha'))
          checkout = File.join(workspace, 'worktrees', slug, 'sample')
          assert_equal(tagged_commit, git_capture_success('git', '-C', checkout, 'rev-parse', 'HEAD').strip)
          registered_bytes = File.binread(manifest_path)
          add.call(tag)
          assert_equal(registered_bytes, File.binread(manifest_path))
          assert_equal(sibling_head, git_capture_success('git', '-C', other_path, 'rev-parse', 'HEAD'))
          assert_equal("unregistered-sibling\n", git_capture_success('git', '-C', other_path, 'branch', '--show-current'))
          assert_equal("unrelated\n", git_capture_success('git', '-C', unrelated_path, 'branch', '--show-current'))
          File.write(manifest_path, YAML.dump(added.merge('repositories' => added.fetch('repositories').reject { |item| item['name'] == 'other' })))
          [other_path, unrelated_path].each do |sibling|
            assert_git_success('git', "--git-dir=#{other}", 'worktree', 'remove', sibling)
          end
          repo = YAML.safe_load_file(manifest_path).fetch('repositories').fetch(0)
          base = repo.fetch('initial_base_sha')
          assert_match(/\A[0-9a-f]{40}\z/, base)
          runner.worktree_capture_comparison(slug, 'sample', as_is: true, base: nil, head: nil)
          runner.worktree_show_comparison(slug, 'sample', as_is: true, json: true)
          assert_equal('def', JSON.parse(out.string.lines.last).dig('pair', 'head'))
          runner.worktree_show_comparison(slug, 'sample', as_is: true, json: false)
          assert_equal(['abc..def (fallback)', 'check base'], out.string.lines.last(2).map(&:strip))
          detail = 'a different comparison is already saved for this head'
          File.write(comparison_refusal, "workspace-portal: #{detail}")
          error = assert_raises(DevSession::Error) do
            runner.worktree_capture_comparison(slug, 'sample', as_is: true, base: nil, head: nil)
          end
          assert_equal(detail, error.message)
          File.write(comparison_refusal, "workspace-portal: #{detail}\nprivate helper output")
          error = assert_raises(DevSession::Error) do
            runner.worktree_capture_comparison(slug, 'sample', as_is: true, base: nil, head: nil)
          end
          assert_equal('Could not verify the managed session for this worktree command.', error.message)
          File.write(comparison_refusal, 'workspace-portal: review base commit is unavailable locally: private Git detail')
          error = assert_raises(DevSession::Error) do
            runner.worktree_review_base(slug, 'sample', as_is: true, base: 'c' * 40, clear: false, json: false)
          end
          assert_equal('review base commit is unavailable locally', error.message)
          File.unlink(comparison_refusal)
          runner.worktree_review_base(slug, 'sample', as_is: true, base: nil, clear: false, json: false)
          runner.worktree_remove(slug, 'sample', as_is: true, force: false)
          assert_equal(base, YAML.safe_load_file(manifest_path).fetch('repositories').fetch(0).fetch('final_head_sha'))
          add.call(nil)
          after = YAML.safe_load_file(manifest_path)
          assert_equal(base, after.fetch('repositories').fetch(0).fetch('initial_base_sha'))
          assert_equal(manifest, after.merge('repositories' => []))
          assert_equal(before, %w[plan.md state.md].map { |file| File.binread(File.join(tracking, file)) })
          File.write(held_path, '')
          original = File.binread(manifest_path)
          error = assert_raises(DevSession::Error) { runner.worktree_remove(slug, 'sample', as_is: true, force: false) }
          assert_equal('Could not verify the managed session for this worktree command.', error.message)
          assert_equal(original, File.binread(manifest_path))
          assert_path_exists(File.join(workspace, 'worktrees', slug, 'sample', '.git'))
          File.unlink(held_path)

          branch = "#{slug}-advanced"
          path = File.join(workspace, 'worktrees', slug, 'advanced')
          assert_git_success('git', "--git-dir=#{repository}", 'worktree', 'add', '-b', branch, path, 'master')
          assert_git_success('git', '-C', path, '-c', 'user.name=Test User', '-c', 'user.email=test@example.invalid',
                             'commit', '--allow-empty', '-m', 'Advance the original branch')
          head = git_capture_success('git', '-C', path, 'rev-parse', 'HEAD').strip
          file = File.join(path, 'README.md')
          File.binwrite(file, "staged edit\n")
          assert_git_success('git', '-C', path, 'add', 'README.md')
          File.binwrite(file, "unstaged edit\n")
          index = git_capture_success('git', '-C', path, 'ls-files', '--stage')
          register = lambda do |project, requested_branch|
            runner.worktree_add(slug, project, as_is: true, name: 'advanced', branch: requested_branch, base: nil, fetch: false)
          end
          assert_git_success('git', "--git-dir=#{other}", 'branch', branch, 'master')
          error = assert_raises(DevSession::Error) { register.call('other', branch) }
          assert_includes(error.message, 'worktree belongs to a different repository')
          error = assert_raises(DevSession::Error) { register.call('sample', 'master') }
          assert_includes(error.message, 'worktree uses unexpected branch')
          assert_equal(original, File.binread(manifest_path))

          register.call('sample', branch)
          registered = File.binread(manifest_path)
          register.call('sample', branch)
          assert_equal(registered, File.binread(manifest_path))
          retained = YAML.safe_load(registered)
          rows = retained.fetch('repositories').select { |row| row.fetch('name') == 'advanced' }
          assert_equal(1, rows.length)
          assert_equal(['sample', branch, 'master'], rows.first.values_at('project', 'branch', 'default_branch'))
          refute(rows.first.key?('initial_base_sha'))
          assert_equal(YAML.safe_load(original), retained.merge('repositories' => retained.fetch('repositories') - rows))
          assert_equal(head, git_capture_success('git', '-C', path, 'rev-parse', 'HEAD').strip)
          assert_equal(index, git_capture_success('git', '-C', path, 'ls-files', '--stage'))
          assert_equal("unstaged edit\n", File.binread(file))

          # A new checkout may cross Git before authority is withdrawn.
          # Keep its attached branch and let a later authorized retry adopt it.
          blocked = File.join(workspace, 'worktrees', slug, 'blocked')
          hook = File.join(repository, 'hooks', 'post-checkout')
          File.write(hook, "#!/bin/sh\ntouch #{held_path.shellescape}\n", perm: 0o700)
          error = assert_raises(DevSession::Error) do
            runner.worktree_add(slug, 'sample', as_is: true, name: 'blocked', branch: 'blocked', base: 'master', fetch: false)
          end
          assert_equal('Could not verify the managed session for this worktree command.', error.message)
          assert_equal(registered, File.binread(manifest_path))
          blocked_head = git_capture_success('git', '-C', blocked, 'rev-parse', 'HEAD')
          File.unlink(hook)
          File.unlink(held_path)
          runner.worktree_add(slug, 'sample', as_is: true, name: 'blocked', branch: 'blocked', base: nil, fetch: false)
          assert_equal(blocked_head, git_capture_success('git', '-C', blocked, 'rev-parse', 'HEAD'))
          resumed = YAML.safe_load_file(manifest_path).fetch('repositories').find { |item| item['name'] == 'blocked' }
          refute(resumed.key?('initial_base_sha'))
        end
      end
      assert_includes(File.readlines(proof_log, chomp: true), 'capture-comparison')
      assert_includes(File.readlines(proof_log, chomp: true), 'review-base')
      assert_includes(out.string.lines.map(&:strip), 'automatic')
    end
  end

  def test_pi_worktrees_preserve_creation_and_register_capture_remove_without_tmux
    [false, true].each do |fork|
      with_workspace do |workspace|
        create_bare_repo(workspace, 'sample')
        runner, records, paths, authority_path = pi_worktree_fixture(workspace, fork:)
        slug = records[:intent]['slug']
        before = paths.to_h { |key, path| [key, File.binread(path)] }
        manifest_path = File.join(workspace, 'work', slug, 'portal.yml')
        original_manifest = YAML.safe_load(File.read(manifest_path))
        runner.worktree_add(slug, 'sample', as_is: true, name: nil, branch: nil, base: 'master', fetch: false)
        path = File.join(workspace, 'worktrees', slug, 'sample')
        manifest = YAML.safe_load(File.read(manifest_path))
        base = manifest['repositories'][0]['initial_base_sha']
        assert_match(/\A[0-9a-f]{40}\z/, base)
        assert_equal(original_manifest, manifest.reject { |key, _| key == 'repositories' }.merge('repositories' => []))
        runner.worktree_capture_comparison(slug, 'sample', as_is: true, base: base, head: base)
        captured = JSON.parse(File.read(File.join(workspace, 'captured-args.json')))
        assert_equal('capture-comparison', captured[0])
        assert_includes(captured, slug)
        assert_equal(base, captured[captured.index('--head') + 1])
        File.write(File.join(path, 'dirty.txt'), 'preserve dirty data')
        assert_raises(DevSession::Error) { runner.worktree_remove(slug, 'sample', as_is: true, force: false) }
        File.unlink(File.join(path, 'dirty.txt'))
        runner.worktree_remove(slug, 'sample', as_is: true, force: false)
        refute_path_exists(path)
        repository = File.join(workspace, 'repos/sample.git')
        assert_git_success('git', "--git-dir=#{repository}", 'show-ref', '--verify', 'refs/heads/' + slug)
        manifest = YAML.safe_load(File.read(manifest_path))
        assert_equal(base, manifest['repositories'][0]['final_head_sha'])
        # Cache retirement and a later current binding/generation remain valid.
        File.unlink(paths[:receipt])
        records[:binding]['revision'] += 1
        File.write(paths[:binding], JSON.generate(records[:binding]))
        authority = JSON.parse(File.read(authority_path))
        authority['binding_revision'] += 1
        authority['generation'] = '7' * 64
        File.write(authority_path, JSON.generate(authority))
        runner.worktree_add(slug, 'sample', as_is: true, name: nil, branch: nil, base: nil, fetch: false)
        assert_equal(base, YAML.safe_load(File.read(manifest_path))['repositories'][0]['initial_base_sha'])
        runner.worktree_remove(slug, 'sample', as_is: true, force: false)
        before.each { |key, bytes| assert_equal(bytes, File.binread(paths[key])) unless [:receipt, :binding].include?(key) }
        assert_equal(original_manifest['backend'], YAML.safe_load(File.read(manifest_path))['backend'])
      end
    end
  end

  def test_pi_worktree_admission_refuses_incomplete_or_replaced_ownership_before_git
    %w[completion companion manifest tracking incarnation inode authority lifecycle waiting].each do |fault|
      with_workspace do |workspace|
        create_bare_repo(workspace, 'sample')
        runner, records, paths, authority_path = pi_worktree_fixture(workspace)
        slug = records[:intent]['slug']
        case fault
        when 'completion', 'companion' then File.unlink(paths[fault == 'completion' ? :completion : :intent])
        when 'manifest' then File.unlink(File.join(workspace, 'work', slug, 'portal.yml'))
        when 'tracking' then File.write(File.join(workspace, 'work', slug, 'state.md'), "---\nlifecycle: archived\n---\n")
        when 'incarnation'
          binding = records[:binding].merge('session_incarnation' => 'f' * 64)
          File.write(paths[:binding], JSON.generate(binding))
        when 'inode'
          completion = records[:completion].merge('trackingInode' => records[:completion]['trackingInode'] + 1)
          File.write(paths[:completion], JSON.generate(completion))
        when 'authority' then File.write(authority_path, JSON.generate(JSON.parse(File.read(authority_path)).merge('state' => 'starting')))
        when 'lifecycle'
          path = runner.send(:lifecycle_journal_file, slug, 'archive')
          FileUtils.mkdir_p(File.dirname(path)); File.write(path, '{}')
        when 'waiting'
          original = runner.method(:with_host_lock)
          runner.define_singleton_method(:with_host_lock) do |*args, **options, &block|
            changed = records[:binding].merge('session_incarnation' => 'f' * 64)
            File.write(paths[:binding], JSON.generate(changed))
            original.call(*args, **options, &block)
          end
        end
        assert_raises(DevSession::Error, fault) { runner.worktree_add(slug, 'sample', as_is: true, name: nil, branch: nil, base: 'master', fetch: false) }
        refute_path_exists(File.join(workspace, 'worktrees', slug, 'sample'))
        refute(Open3.capture3('git', "--git-dir=#{File.join(workspace, 'repos/sample.git')}", 'show-ref', '--verify', 'refs/heads/' + slug).last.success?)
      end
    end
  end

  def test_review_base_uses_portal_bridge_and_preserves_registration
    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      runner, records, = pi_worktree_fixture(workspace)
      slug = records[:intent]['slug']
      runner.worktree_add(slug, 'sample', as_is: true, name: nil, branch: nil, base: 'master', fetch: false)
      manifest_path = File.join(workspace, 'work', slug, 'portal.yml')
      manifest = File.binread(manifest_path)
      base = YAML.safe_load(manifest).fetch('repositories').first.fetch('initial_base_sha')
      portal = File.join(workspace, 'capture.rb')
      File.write(portal, <<~RUBY)
        require 'json'
        File.write(#{File.join(workspace, 'captured-args.json').inspect}, JSON.generate(ARGV))
        index = ARGV.index('--base')
        puts JSON.generate('base' => index ? ARGV[index + 1] : '')
      RUBY
      runner.worktree_show_comparison(slug, 'sample', as_is: true, json: true)
      shown = JSON.parse(File.read(File.join(workspace, 'captured-args.json')))
      assert_equal('show-comparison', shown.first)
      assert_equal(['--slug', slug, '--name', 'sample'], shown.last(4))
      runner.worktree_review_base(slug, 'sample', as_is: true, base: base, clear: false, json: true)
      captured = JSON.parse(File.read(File.join(workspace, 'captured-args.json')))
      assert_equal('review-base', captured.first)
      assert_equal(base, captured[captured.index('--base') + 1])
      runner.worktree_review_base(slug, 'sample', as_is: true, base: nil, clear: true, json: false)
      assert_includes(JSON.parse(File.read(File.join(workspace, 'captured-args.json'))), '--clear')
      runner.worktree_review_base(slug, 'sample', as_is: true, base: nil, clear: false, json: true)
      refute_includes(JSON.parse(File.read(File.join(workspace, 'captured-args.json'))), '--clear')
      assert_raises(DevSession::Error) do
        runner.worktree_review_base(slug, 'sample', as_is: true, base: base, clear: true, json: true)
      end
      assert_equal(manifest, File.binread(manifest_path))
    end
  end

  def pi_worktree_fixture(workspace, fork: false)
    portal = File.join(workspace, 'capture.rb')
    File.write(portal, "require 'json'; File.write(#{File.join(workspace, 'captured-args.json').inspect}, JSON.generate(ARGV)); puts '{}'\n")
    pi_ready_session_fixture(workspace, fork:, env: {DevSession::ENV_PORTAL_COMMAND => [RbConfig.ruby, portal].shelljoin})
  end

  def test_worktree_add_and_remove_keep_branch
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
      assert(File.exist?(File.join(path, '.git')))
      manifest = YAML.safe_load(File.read(File.join(workspace, 'work', '2026-06-06-demo', 'portal.yml')))
      refute(manifest.key?('codex'))
      refute(manifest.key?('creation'))
      assert_equal([], manifest.fetch('artifacts'))
      assert_equal(1, manifest.fetch('repositories').length)

      runner.worktree_remove('demo', 'sample', as_is: false, force: false)

      refute(File.exist?(path))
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

  def test_worktree_add_records_github_comparison_metadata
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      repository = File.join(workspace, 'repos', 'sample.git')
      assert_git_success(
        'git',
        "--git-dir=#{repository}",
        'remote',
        'set-url',
        'origin',
        'git@github.com:example-org/sample.git'
      )

      runner_for(workspace).worktree_add(
        'demo',
        'sample',
        as_is: false,
        name: nil,
        branch: nil,
        base: 'master',
        fetch: false
      )

      manifest = YAML.safe_load(
        File.read(File.join(workspace, 'work', '2026-06-06-demo', 'portal.yml'))
      )
      metadata = manifest.fetch('repositories').fetch(0)
      assert_equal('sample', metadata['name'])
      assert_equal('sample', metadata['project'])
      assert_equal('example-org/sample', metadata['github'])
      assert_equal('2026-06-06-demo', metadata['branch'])
      assert_equal('master', metadata['default_branch'])
      assert_match(/\A[0-9a-f]{40}\z/, metadata['initial_base_sha'])
    end
  end

  def test_worktree_add_preserves_one_immutable_base_when_readding_registered_branch
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      repository = File.join(workspace, 'repos', 'sample.git')
      slug = '2026-06-06-demo'
      path = File.join(workspace, 'worktrees', slug, 'sample')
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      runner.send(:ensure_portal_manifest, slug, tracking_only: true)
      commit_tracking(workspace, slug, lifecycle: 'active')
      base_sha = git_capture_success('git', "--git-dir=#{repository}", 'rev-parse', 'master').strip
      runner.worktree_add(
        slug,
        'sample',
        as_is: true,
        name: nil,
        branch: slug,
        base: 'master',
        fetch: false
      )
      runner.worktree_remove(slug, 'sample', as_is: true, force: false)
      source = File.join(workspace, 'source-sample')
      assert_git_success('git', '-C', source, 'commit', '--allow-empty', '-m', 'advance default')
      assert_git_success('git', "--git-dir=#{repository}", 'fetch', 'origin',
                         '+refs/heads/master:refs/heads/master', '+refs/heads/master:refs/remotes/origin/master')
      refute_equal(base_sha, git_capture_success('git', "--git-dir=#{repository}", 'rev-parse', 'master').strip)
      runner.worktree_add(slug, 'sample', as_is: true, name: nil, branch: slug, base: nil, fetch: false)

      manifest = YAML.safe_load(File.read(File.join(workspace, 'work', slug, 'portal.yml')))
      metadata = manifest.fetch('repositories').fetch(0)
      assert_equal(base_sha, metadata['initial_base_sha'])
      assert_equal(slug, metadata['branch'])
      assert_equal(base_sha, git_capture_success('git', '-C', path, 'rev-parse', 'HEAD').strip)
    end
  end

  def test_worktree_add_recovers_unregistered_checkout_without_inventing_a_base
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      repository = File.join(workspace, 'repos', 'sample.git')
      slug = '2026-06-06-demo'
      path = File.join(workspace, 'worktrees', slug, 'sample')
      runner = runner_for(workspace)
      runner.ensure_tracking_files(slug)
      runner.send(:ensure_portal_manifest, slug)
      commit_tracking(workspace, slug, lifecycle: 'active')
      head = git_capture_success('git', "--git-dir=#{repository}", 'rev-parse', 'master').strip
      assert_git_success('git', "--git-dir=#{repository}", 'worktree', 'add', '-b', slug, path, head)

      error = assert_raises(DevSession::Error) do
        runner.worktree_add(slug, 'sample', as_is: true, name: nil, branch: slug, base: 'master', fetch: false)
      end
      assert_includes(error.message, 'historical base requires reviewed structured evidence')
      runner.worktree_add(slug, 'sample', as_is: true, name: nil, branch: slug, base: nil, fetch: false)

      manifest = YAML.safe_load(File.read(File.join(workspace, 'work', slug, 'portal.yml')))
      metadata = manifest.fetch('repositories').fetch(0)
      refute(metadata.key?('initial_base_sha'))
      assert_equal(slug, metadata.fetch('branch'))
      assert_equal(head, git_capture_success('git', '-C', path, 'rev-parse', 'HEAD').strip)
      runner.worktree_remove(slug, 'sample', as_is: true, force: false)
      runner.worktree_add(slug, 'sample', as_is: true, name: nil, branch: slug, base: nil, fetch: false)
      restored = YAML.safe_load(File.read(File.join(workspace, 'work', slug, 'portal.yml')))
      refute(restored.fetch('repositories').first.key?('initial_base_sha'))
      assert_equal(head, git_capture_success('git', '-C', path, 'rev-parse', 'HEAD').strip)
    end
  end

  def test_explicit_base_does_not_change_recorded_default_branch
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample')
      repository = File.join(workspace, 'repos', 'sample.git')
      assert_git_success('git', "--git-dir=#{repository}", 'branch', 'release', 'master')

      runner_for(workspace).worktree_add(
        'demo',
        'sample',
        as_is: false,
        name: nil,
        branch: nil,
        base: 'release',
        fetch: false
      )

      manifest = YAML.safe_load(
        File.read(File.join(workspace, 'work', '2026-06-06-demo', 'portal.yml'))
      )
      assert_equal('master', manifest.dig('repositories', 0, 'default_branch'))
    end
  end

  def test_workspace_repository_worktree_can_be_finalized_with_stable_identity
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      assert_git_success('git', 'init', '-b', 'master', workspace)
      configure_git_identity(workspace)
      File.write(File.join(workspace, 'README.md'), "# Workspace\n")
      assert_git_success('git', '-C', workspace, 'add', 'README.md')
      assert_git_success('git', '-C', workspace, 'commit', '-m', 'initial workspace')
      remote = File.join(workspace, 'workspace-origin.git')
      assert_git_success('git', 'init', '--bare', remote)
      assert_git_success(
        'git', '-C', workspace, 'remote', 'add', 'origin',
        'git@github.com:example-org/example-workspace-workspace.git'
      )
      assert_git_success(
        'git', '-C', workspace, 'config',
        "url.#{remote}.insteadOf", 'git@github.com:example-org/example-workspace-workspace.git'
      )
      assert_git_success('git', '-C', workspace, 'push', 'origin', 'master')
      slug = '2026-06-06-demo'
      runner = runner_for(workspace)
      runner.worktree_add(
        slug,
        'workspace',
        as_is: true,
        name: nil,
        branch: slug,
        base: 'master',
        fetch: false
      )
      path = File.join(workspace, 'worktrees', slug, 'workspace')
      assert(File.exist?(File.join(path, '.git')))

      merge_registered_branches(workspace, slug)
      commit_tracking(workspace, slug, lifecycle: 'complete')
      finalize_core(runner, slug, as_is: true)

      refute(File.exist?(path))
      manifest = YAML.safe_load(
        File.read(File.join(workspace, 'archive', slug, 'portal.yml'))
      )
      repository = manifest.fetch('repositories').fetch(0)
      assert_equal('workspace', repository['name'])
      assert_equal('example-org/example-workspace-workspace', repository['github'])
      assert_match(/\A[0-9a-f]{40}\z/, repository['final_head_sha'])
      assert_git_success(
        'git', '-C', workspace, 'show-ref', '--verify', '--quiet',
        "refs/heads/#{slug}"
      )
    end
  end

  def test_worktree_add_accepts_an_in_root_repository_alias
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      create_bare_repo(workspace, 'sample-storage')
      FileUtils.ln_s(
        'sample-storage.git',
        File.join(workspace, 'repos', 'sample.git')
      )

      runner_for(workspace).worktree_add(
        'demo',
        'sample',
        as_is: false,
        name: nil,
        branch: nil,
        base: 'master',
        fetch: false
      )

      assert(
        File.directory?(
          File.join(workspace, 'worktrees', '2026-06-06-demo', 'sample')
        )
      )
    end
  end

  def test_worktree_add_refuses_an_external_repository_alias
    skip 'git is not available' unless command_available?('git')

    with_workspace do |workspace|
      Dir.mktmpdir('external-dev-session-repository') do |external|
        FileUtils.mkdir_p(File.join(external, 'repos'))
        create_bare_repo(external, 'sample')
        FileUtils.ln_s(
          File.join(external, 'repos', 'sample.git'),
          File.join(workspace, 'repos', 'sample.git')
        )
        commands = []
        command_runner = CallbackCommandRunner.new(
          out: StringIO.new,
          err: StringIO.new
        ) { |argv| commands << argv }
        runner = DevSession::Runner.new(
          workspace:,
          command_runner:,
          tmux: NullTmux.new,
          out: StringIO.new,
          err: StringIO.new,
          today: TODAY
        )

        error = assert_raises(DevSession::Error) do
          runner.worktree_add(
            'demo',
            'sample',
            as_is: false,
            name: nil,
            branch: nil,
            base: 'master',
            fetch: true
          )
        end

        assert_match(/outside the canonical repository root/, error.message)
        refute(commands.any? { |argv| argv.include?('fetch') })
        refute(
          File.exist?(
            File.join(workspace, 'worktrees', '2026-06-06-demo', 'sample')
          )
        )
        refute_git_success(
          'git',
          "--git-dir=#{File.join(external, 'repos', 'sample.git')}",
          'show-ref',
          '--verify',
          '--quiet',
          'refs/heads/2026-06-06-demo'
        )
      end
    end
  end

end
