# frozen_string_literal: true

require 'timeout'
require_relative '../support/workspace_host_test_case'

class WorkspaceHostTest < Minitest::Test
  def test_same_package_worktree_projects_the_selected_registry
    with_portal_serving_fixture do |host, paths, commands|
      runtime = File.realpath(paths.fetch(:profile))
      registry = host.instance_variable_get(:@config)
      host.instance_variable_get(:@env).delete('DEV_WORKSPACES_CONFIG')
      host.define_singleton_method(:codex_version) { |_command| '1.2.3' }
      dispatch = []
      host.define_singleton_method(:exec_with_workspace) do |_entry, command, *args, environment:|
        dispatch.replace([command, args, environment])
      end

      argv = %w[worktree add 2026-06-06-fixture sample --as-is]
      assert_equal(0, host.run('dev-session', ['--workspace', 'fixture', *argv]))
      command, args, environment = dispatch
      assert_equal(File.join(runtime, 'libexec/workspace-portal/dev-session'), command)
      assert_equal(argv, args.drop(args.index('--') + 1))
      assert_equal(registry, environment.fetch('DEV_WORKSPACES_CONFIG'))
      assert_equal('fixture', environment.fetch('DEV_WORKSPACE_NAME'))
      assert_equal(runtime, args.fetch(args.index('--expected-host-generation') + 1))
      assert_includes(args, '--expected-host-profile-token')
      assert_includes(args, '--transition-lock')
      assert_empty(commands)
    end
  end

  def test_bare_public_worktree_uses_host_home_with_a_native_shell_home
    with_portal_serving_fixture do |host, paths, _commands|
      runtime = File.realpath(paths.fetch(:profile))
      owner_home = host.instance_variable_get(:@home)
      registry = File.join(owner_home, '.config/dev-workspaces/registry.json')
      state = File.join(owner_home, '.local/state/dev-workspaces')
      FileUtils.mkdir_p([File.dirname(registry), state])
      FileUtils.cp(host.instance_variable_get(:@config), registry)
      File.symlink(runtime, File.join(state, 'profile'))

      sources = File.expand_path('../../libexec', __dir__)
      FileUtils.cp(Dir[File.join(sources, 'workspace-*.rb')], File.join(runtime, 'libexec'))
      host_entry = File.join(runtime, 'libexec/workspace-host')
      FileUtils.cp(File.join(sources, 'workspace-host'), host_entry)
      contract = File.expand_path('../../portal/internal/session/runtime-contract.json', __dir__)
      FileUtils.cp(contract, File.join(runtime, 'share/workspace-portal/runtime-contract.json'))
      File.write(File.join(runtime, 'bin/dev-session'), <<~SH, perm: 0o700)
        #!/bin/sh
        export DEV_WORKSPACE_HOST_MODE=dev-session
        exec "#{RbConfig.ruby}" "#{host_entry}" "$@"
      SH
      tools = File.join(runtime, 'share/dev-workspace/session-tools')
      FileUtils.mkdir_p(tools)
      File.symlink('../../../bin/dev-session', File.join(tools, 'dev-session'))
      File.write(File.join(runtime, 'libexec/workspace-portal/dev-session'), <<~RUBY, perm: 0o700)
        #!#{RbConfig.ruby}
        require 'json'
        selected = %w[--host-profile --expected-host-generation --authority-dir].map do |flag|
          ARGV.fetch(ARGV.index(flag) + 1)
        end
        puts JSON.generate([ENV.fetch('DEV_WORKSPACES_CONFIG'), ENV.fetch('HOME'),
                           ENV.fetch('DEV_WORKSPACE_HOST_HOME'), *selected, ARGV.drop(ARGV.index('--') + 1)])
      RUBY
      environment = {
        'PATH' => "#{tools}:#{owner_home}/bin:#{ENV.fetch('PATH')}",
        'XDG_RUNTIME_DIR' => File.join(owner_home, 'runtime'),
        'DEV_WORKSPACES_SYSTEM_CODEX' => host.instance_variable_get(:@system_codex)
      }
      argv = %w[worktree add 2026-06-06-fixture sample --as-is]
      [environment.merge('HOME' => owner_home),
       environment.merge('HOME' => paths.fetch(:workspace), 'DEV_WORKSPACE_HOST_HOME' => owner_home)].each do |env|
        output, error, status = Open3.capture3(env, '/bin/sh', '-ec', 'dev-session "$@"', 'sh', *argv,
          chdir: paths.fetch(:workspace), unsetenv_others: true)
        assert(status.success?, error)
        authority = File.join(env.fetch('XDG_RUNTIME_DIR'), 'dev-workspaces/fixture/authority')
        assert_equal([registry, env.fetch('HOME'), owner_home, File.join(state, 'profile'), runtime, authority, argv], JSON.parse(output))
      end
    end
  end

  def test_portal_serving_replaces_only_the_declared_instance_link
    with_portal_serving_fixture do |host, paths, commands|
      original_profile = File.readlink(paths.fetch(:profile))
      original_other = File.readlink(paths.fetch(:other))
      host.send(:portal_serving, ['install'])
      assert_equal(paths.fetch(:candidate), File.readlink(paths.fetch(:link)))
      assert_equal(original_profile, File.readlink(paths.fetch(:profile)))
      assert_equal(original_other, File.readlink(paths.fetch(:other)))
      assert_equal([
        ['systemctl', '--user', 'stop', paths.fetch(:unit)],
        ['systemctl', '--user', 'daemon-reload'],
        ['systemctl', '--user', 'start', paths.fetch(:unit)]
      ], commands)

      launch = []
      host.define_singleton_method(:run_portal) { |args, **options| launch << [args, options] }
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['other']) }
      host.send(:run_selected_portal, ['fixture'])
      assert_equal([[['fixture'], {runtime_package: original_profile, compatible_serving: true}]], launch)

      commands.clear
      host.send(:portal_serving, ['install'])
      assert_empty(commands)
      host.send(:portal_serving, ['restore'])
      refute(File.symlink?(paths.fetch(:link)))
      assert_equal(original_profile, File.readlink(paths.fetch(:profile)))
      assert_equal(original_other, File.readlink(paths.fetch(:other)))
      assert_equal(['systemctl', '--user', 'start', paths.fetch(:unit)], commands.last)
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
    end
  end

  def test_portal_serving_refuses_foreign_unit_and_runtime_drift
    with_portal_serving_fixture do |host, paths, commands|
      File.symlink(paths.fetch(:other), paths.fetch(:link))
      assert_raises(DevWorkspaceHost::Error) { host.send(:portal_serving, ['install']) }
      assert_empty(commands)
      File.unlink(paths.fetch(:link))

      File.unlink(paths.fetch(:profile))
      File.symlink(File.dirname(paths.fetch(:profile)), paths.fetch(:profile))
      assert_raises(DevWorkspaceHost::Error) { host.send(:portal_serving, ['install']) }
      assert_empty(commands)
    end
  end

  def test_selected_portal_uses_the_original_runtime_cluster_providers
    with_portal_serving_fixture do |host, paths, commands|
      serving = paths.fetch(:serving)
      runtime = File.realpath(paths.fetch(:profile))
      catalog_path = File.join(serving, 'share/dev-workspace/extensions.json')
      catalog = JSON.parse(File.read(catalog_path))
      File.write(catalog_path, JSON.generate(catalog.merge('clusterProviders' => [])))
      host.instance_variable_get(:@env)['DEV_WORKSPACES_EXTENSION_CATALOG'] = catalog_path
      File.write(File.join(paths.fetch(:workspace), '.dev-workspace.json'), JSON.generate(
        'schema' => 2, 'displayLabel' => 'Development workspace',
        'hostLabel' => 'build host', 'sshHost' => '',
        'developmentClusterProviders' => %w[alpha beta],
        'portal' => {'hostname' => 'fixture.workspace.example.test', 'aliases' => []}
      ))
      File.symlink(paths.fetch(:candidate), paths.fetch(:link))
      host.define_singleton_method(:codex_version) { |_command| '1.2.3' }
      host.define_singleton_method(:find_command) { |_command| '/fixture/bin/tmux' }
      execution = []
      host.define_singleton_method(:exec) { |_environment, *argv| execution.replace(argv) }

      host.send(:run_selected_portal, ['fixture'])

      assert_equal(File.join(serving, 'bin/workspace-portal'), execution.first)
      assert_equal(runtime, execution.fetch(execution.index('--package-root') + 1))
      assert_includes(execution, '--compatible-serving')
      providers = execution.each_cons(2).filter_map { |flag, value| value if flag == '--cluster-provider' }
      assert_equal(%w[alpha beta].map { |id| "#{id}=#{id.capitalize}=#{runtime}/libexec/workspace-portal/#{id}-devcluster" }, providers)
      assert_empty(commands)
    end
  end

  def test_serve_only_portal_uses_selected_package_and_ordinary_runtime
    with_portal_serving_fixture(fresh: true) do |fixture, paths, commands|
      paired = paths.fetch(:serving)
      runtime = File.realpath(paths.fetch(:profile))
      web = make_package(File.dirname(paired), 'web')
      unit = File.join(web, 'share/dev-workspace/portal-serving', paths.fetch(:unit))
      FileUtils.mkdir_p(File.dirname(unit))
      FileUtils.cp(paths.fetch(:candidate), unit)
      paired_marker, web_marker = [paired, web].map { |root| File.join(root, 'share/dev-workspace/portal-serving.json') }
      declaration = {
        'schema' => 1, 'workspaceName' => 'fixture', 'workspaceRoot' => paths.fetch(:workspace),
        'runtimeRoot' => runtime, 'reader' => '/fixture/bin/snajpagent', 'freshManagedNew' => true
      }
      File.write(paired_marker, JSON.generate(declaration))
      web_declaration = declaration.merge('pairedPackage' => paired, 'reader' => '/fixture/bin/display-child')
      File.write(web_marker, JSON.generate(web_declaration))
      File.symlink(paths.fetch(:candidate), paths.fetch(:link))
      File.unlink(paths.fetch(:cli))
      cli = File.join(paired, 'bin/dev-session')
      File.symlink(cli, paths.fetch(:cli))

      host = DevWorkspaceHost::Host.new(env: fixture.instance_variable_get(:@env))
      host.define_singleton_method(:package_root) { web }
      host.define_singleton_method(:portal_serving_store_path?) { |path| [runtime, paired, web].include?(path) }
      host.define_singleton_method(:codex_version) { |_command| '1.2.3' }
      host.define_singleton_method(:find_command) { |_command| '/fixture/bin/tmux' }
      execution = []
      host.define_singleton_method(:exec) { |_environment, *argv| execution.replace(argv) }

      host.send(:run_selected_portal, ['fixture'])
      assert_equal(File.join(web, 'bin/workspace-portal'), execution.first)
      assert_equal(runtime, execution.fetch(execution.index('--package-root') + 1))
      assert_equal(cli, execution.fetch(execution.index('--dev-session') + 1))
      assert_includes(execution, '--compatible-serving')
      execution.clear

      %w[install restore close-new].each do |command|
        assert_raises(DevWorkspaceHost::Error) { host.send(:portal_serving, [command]) }
      end
      entry = {'name' => 'fixture', 'root' => paths.fetch(:workspace), 'hostname' => 'fixture.workspace.example.test'}
      assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, 'attach'))
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:dispatch, %w[--workspace fixture start sample --backend snajpagent], 'dev-session')
      end
      assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'team') }
      %w[archive delete revive].each do |command|
        assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, command) }
        assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, command, managed_lifecycle: true))
        assert_raises(DevWorkspaceHost::Error) do
          host.send(:dispatch_serving_packages, entry.merge('name' => 'other'), command, managed_lifecycle: true)
        end
      end
      assert_equal(cli, File.readlink(paths.fetch(:cli)))
      assert_equal(paths.fetch(:candidate), File.readlink(paths.fetch(:link)))

      own_cli = File.join(web, 'bin/dev-session')
      own_reader = File.join(runtime, 'bin/snajpagent')
      own_writer = web_declaration.merge('reader' => own_reader, 'useOwnWriter' => true)
      File.write(web_marker, JSON.generate(own_writer))
      host.send(:run_selected_portal, ['fixture'])
      assert_equal(File.join(web, 'bin/workspace-portal'), execution.first)
      assert_equal(runtime, execution.fetch(execution.index('--package-root') + 1))
      assert_equal(own_cli, execution.fetch(execution.index('--dev-session') + 1))
      assert_equal(cli, File.readlink(paths.fetch(:cli)))
      assert_equal(paths.fetch(:candidate), File.readlink(paths.fetch(:link)))
      execution.clear

      %w[attach worktree team archive delete revive list].each do |command|
        assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, command))
      end
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:dispatch_serving_packages, entry, 'archive', managed_lifecycle: true)
      end
      assert_equal([runtime, runtime], host.send(:dispatch_serving_packages, entry, 'current'))
      assert_equal([runtime, runtime], host.send(:dispatch_serving_packages, {'name' => 'other'}, 'team'))
      _, private_command, arguments = host.send(:dev_session_invocation, entry, ['revive', 'example'],
                                                transition_lock: true, package: runtime, command_package: web)
      assert_equal(File.join(web, 'libexec/workspace-portal/dev-session'), private_command)
      assert_equal(runtime, arguments.fetch(arguments.index('--expected-host-generation') + 1))
      assert_equal(File.join(runtime, 'bin/workspace-portal'), arguments.fetch(arguments.index('--portal-command') + 1))
      assert_snajpagent_start_dispatch(host, paths, runtime, web)
      assert_guarded_own_service_and_scan(host, paths, runtime, web, entry)

      %w[install restore close-new].each do |command|
        assert_raises(DevWorkspaceHost::Error) { host.send(:portal_serving, [command]) }
      end
      [
        own_writer.merge('useOwnWriter' => false), own_writer.merge('reader' => ''),
        own_writer.merge('reader' => '/fixture/bin/snajpagent'),
        own_writer.reject { |key, _| key == 'pairedPackage' },
        own_writer.reject { |key, _| key == 'freshManagedNew' }
      ].each do |invalid|
        File.write(web_marker, JSON.generate(invalid))
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
        assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'team') }
      end
      File.write(web_marker, JSON.generate(own_writer))
      File.write(paired_marker, JSON.generate(declaration.merge('pairedPackage' => web)))
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'team') }
      File.write(paired_marker, JSON.generate(declaration))

      {paths.fetch(:cli) => File.join(web, 'bin/dev-session'), paths.fetch(:link) => unit, paths.fetch(:profile) => web}.each do |link, target|
        original = File.readlink(link)
        File.unlink(link)
        File.symlink(target, link)
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
        assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'team') }
        assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'worktree') }
        assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'start', managed_start: true) }
        File.unlink(link)
        File.symlink(original, link)
      end
      [{'reader' => ''}, {'workspaceRoot' => '/fixture/other'}, {'freshManagedNew' => false}].each do |drift|
        File.write(paired_marker, JSON.generate(declaration.merge(drift)))
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      end
      File.write(paired_marker, JSON.generate(declaration))
      File.write(web_marker, JSON.generate(web_declaration.merge('reader' => '')))
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }

      primary = make_package(File.dirname(paired), 'primary')
      primary_unit = File.join(primary, 'share/dev-workspace/portal-serving', paths.fetch(:unit))
      FileUtils.mkdir_p(File.dirname(primary_unit))
      FileUtils.cp(unit, primary_unit)
      primary_marker = File.join(primary, 'share/dev-workspace/portal-serving.json')
      File.write(primary_marker, JSON.generate(own_writer))
      replacement_reader = File.join(File.dirname(web), 'passive-reader')
      host.define_singleton_method(:portal_serving_store_path?) do |path|
        [runtime, paired, web, primary, replacement_reader].include?(path)
      end
      viewer = web_declaration.merge('primaryPackage' => primary, 'reader' => File.join(replacement_reader, 'bin/snajpagent'))
      File.write(web_marker, JSON.generate(viewer))

      host.send(:run_selected_portal, ['fixture'])
      assert_equal(File.join(web, 'bin/workspace-portal'), execution.first)
      assert_equal(runtime, execution.fetch(execution.index('--package-root') + 1))
      assert_equal(File.join(primary, 'bin/dev-session'), execution.fetch(execution.index('--dev-session') + 1))
      execution.clear
      assert_snajpagent_start_dispatch(host, paths, runtime, web)
      %w[attach worktree team list].each do |command|
        assert_equal([runtime, primary], host.send(:dispatch_serving_packages, entry, command))
      end
      assert_viewer_service_and_lifecycle_dispatch(host, paths, runtime, web, entry)
      assert_report_pair_dispatch(host, paths, runtime, web)
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:dispatch_serving_packages, entry, 'archive', managed_lifecycle: true)
      end
      assert_equal(cli, File.readlink(paths.fetch(:cli)))
      assert_equal(paths.fetch(:candidate), File.readlink(paths.fetch(:link)))
      %w[install restore close-new].each do |command|
        assert_raises(DevWorkspaceHost::Error) { host.send(:portal_serving, [command]) }
      end

      [viewer.merge('primaryPackage' => paired), viewer.merge('primaryPackage' => web),
       viewer.merge('primaryPackage' => runtime), viewer.merge('useOwnWriter' => false),
       viewer.merge('useOwnWriter' => true), viewer.merge('reader' => '')].each do |invalid|
        File.write(web_marker, JSON.generate(invalid))
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      end
      File.write(web_marker, JSON.generate(viewer))
      [own_writer.merge('pairedPackage' => web), own_writer.merge('primaryPackage' => web),
       own_writer.merge('reader' => ''), own_writer.reject { |key, _| key == 'useOwnWriter' }].each do |invalid|
        File.write(primary_marker, JSON.generate(invalid))
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
        assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'start', managed_start: true) }
      end
      File.write(primary_marker, JSON.generate(own_writer))

      successor = own_writer.merge('previousPrimaryPackage' => primary, 'reader' => viewer.fetch('reader'))
      File.write(web_marker, JSON.generate(successor))
      host.send(:run_selected_portal, ['fixture'])
      assert_equal(own_cli, execution.fetch(execution.index('--dev-session') + 1))
      execution.clear
      assert_snajpagent_start_dispatch(host, paths, runtime, web)
      %w[attach worktree team archive delete revive list].each do |command|
        assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, command))
      end
      assert_equal(cli, File.readlink(paths.fetch(:cli)))
      assert_equal(paths.fetch(:candidate), File.readlink(paths.fetch(:link)))
      %w[install restore close-new].each do |command|
        assert_raises(DevWorkspaceHost::Error) { host.send(:portal_serving, [command]) }
      end
      [web, paired, runtime].each do |alias_root|
        File.write(web_marker, JSON.generate(successor.merge('previousPrimaryPackage' => alias_root)))
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      end
      File.write(web_marker, JSON.generate(successor))
      File.write(primary_marker, JSON.generate(own_writer.merge('previousPrimaryPackage' => web)))
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      File.write(primary_marker, JSON.generate(own_writer))

      successor_root = make_package(File.dirname(paired), 'successor')
      successor_unit = File.join(successor_root, 'share/dev-workspace/portal-serving', paths.fetch(:unit))
      FileUtils.mkdir_p(File.dirname(successor_unit))
      FileUtils.cp(unit, successor_unit)
      successor_marker = File.join(successor_root, 'share/dev-workspace/portal-serving.json')
      updated_reader_root, retained_reader_root, previous_reader_root =
        %w[updated-reader retained-reader previous-reader].map { |name| File.join(File.dirname(web), name) }
      host.define_singleton_method(:portal_serving_store_path?) do |path|
        [runtime, paired, web, primary, successor_root, replacement_reader,
         updated_reader_root, retained_reader_root, previous_reader_root].include?(path)
      end
      retained_reader = File.join(retained_reader_root, 'bin/snajpagent')
      previous_reader = File.join(previous_reader_root, 'bin/snajpagent')
      previous_writer = own_writer.merge('reader' => previous_reader)
      File.write(paired_marker, JSON.generate(declaration.merge('reader' => retained_reader)))
      File.write(primary_marker, JSON.generate(previous_writer))
      successor_viewer = viewer.merge('primaryPackage' => successor_root)
      File.write(web_marker, JSON.generate(successor_viewer))
      File.write(successor_marker, JSON.generate(successor))

      host.send(:run_selected_portal, ['fixture'])
      assert_equal(File.join(web, 'bin/workspace-portal'), execution.first)
      assert_equal(runtime, execution.fetch(execution.index('--package-root') + 1))
      assert_equal(File.join(successor_root, 'bin/dev-session'), execution.fetch(execution.index('--dev-session') + 1))
      ordinary = execution.dup
      execution.clear
      initialize_options = %w[--initialize-snajpagent-intake]
      send_options = %w[--durable-snajpagent-send]
      composer_options = %w[--durable-snajpagent-send --durable-snajpagent-composer]
      intake_option_sets = [initialize_options, send_options, composer_options]
      intake_option_sets.each do |options|
        expected = ordinary.dup
        expected.insert(expected.index('--compatible-serving') + 1, *options)
        host.send(:run_selected_portal, ['fixture', *options])
        assert_equal(expected, execution)
        execution.clear
        [['other', *options], ['fixture', *options, *options], ['fixture', *options, 'extra']].each do |argv|
          assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, argv) }
        end
      end
      [initialize_options + send_options, initialize_options + composer_options,
       composer_options + initialize_options, composer_options.reverse,
       %w[--durable-snajpagent-composer], %w[--initialize-snajpagent-intake --durable-snajpagent-composer],
       %w[--durable-snajpagent-send --durable-snajpagent-composer --durable-snajpagent-composer],
       %w[--durable-snajpagent-send --durable-snajpagent-composer=true], %w[--unknown]].each do |options|
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture', *options]) }
      end
      {
        web_marker => [web_declaration, successor, successor_viewer.merge('primaryPackage' => web)],
        successor_marker => [own_writer]
      }.each do |marker, invalid_declarations|
        original = File.read(marker)
        invalid_declarations.each do |invalid|
          File.write(marker, JSON.generate(invalid))
          intake_option_sets.each do |options|
            assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture', *options]) }
          end
        end
        File.write(marker, original)
      end
      {paths.fetch(:cli) => File.join(web, 'bin/dev-session'), paths.fetch(:link) => unit}.each do |link, target|
        original = File.readlink(link)
        FileUtils.ln_sf(target, link)
        intake_option_sets.each do |options|
          assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture', *options]) }
        end
        assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'worktree') }
        FileUtils.ln_sf(original, link)
      end
      assert_empty(execution)
      host.send(:run_selected_portal, ['fixture'])
      assert_equal(ordinary, execution)
      execution.clear
      %w[attach team list].each do |command|
        assert_equal([runtime, successor_root], host.send(:dispatch_serving_packages, entry, command))
      end
      %w[service archive delete revive].each do |command|
        assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, command))
      end
      assert_successor_viewer_worktree_dispatch(host, paths, runtime, web, successor_root, entry)
      assert_snajpagent_start_dispatch(host, paths, runtime, web)
      assert_codex_daybreak_dispatch(host, paths, runtime, web, paired)
      assert_marked_viewer_lifecycle_dispatch(host, paths, runtime, web, entry)

      updated_viewer = successor_viewer.merge('reader' => File.join(updated_reader_root, 'bin/snajpagent'))
      File.write(web_marker, JSON.generate(updated_viewer))
      host.send(:run_selected_portal, ['fixture'])
      assert_equal(File.join(web, 'bin/workspace-portal'), execution.first)
      assert_equal(File.join(successor_root, 'bin/dev-session'), execution.fetch(execution.index('--dev-session') + 1))
      assert_equal([runtime, successor_root], host.send(:dispatch_serving_packages, entry, 'attach'))
      assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, 'archive', managed_lifecycle: true))
      execution.clear

      aliases = [runtime, paired, web, primary, successor_root].map { |path| File.join(path, 'bin/snajpagent') }
      invalid_readers = [retained_reader, previous_reader, '', '/outside/bin/snajpagent', *aliases]
      invalid_viewers = invalid_readers.map { |reader| successor_viewer.merge('reader' => reader) }
      invalid_viewers << successor_viewer.merge('previousPrimaryPackage' => primary)
      invalid_viewers.each do |invalid|
        File.write(web_marker, JSON.generate(invalid))
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
        assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'worktree') }
        assert_raises(DevWorkspaceHost::Error) do
          host.send(:dispatch_serving_packages, entry, 'archive', managed_lifecycle: true)
        end
      end
      File.write(web_marker, JSON.generate(successor_viewer))
      [web, successor_root, paired, runtime].each do |alias_root|
        File.write(successor_marker, JSON.generate(successor.merge('previousPrimaryPackage' => alias_root)))
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
        assert_raises(DevWorkspaceHost::Error) do
          host.send(:dispatch_serving_packages, entry, 'archive', managed_lifecycle: true)
        end
      end
      File.write(successor_marker, JSON.generate(successor))
      [previous_writer.merge('pairedPackage' => web), previous_writer.merge('previousPrimaryPackage' => successor_root)].each do |invalid|
        File.write(primary_marker, JSON.generate(invalid))
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
        assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'start', managed_start: true) }
        assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'worktree') }
      end

      newest = make_package(File.dirname(paired), 'newest')
      newest_marker = File.join(newest, 'share/dev-workspace/portal-serving.json')
      newest_unit = File.join(newest, 'share/dev-workspace/portal-serving', paths.fetch(:unit))
      FileUtils.mkdir_p(File.dirname(newest_unit))
      FileUtils.cp(unit, newest_unit)
      newest_reader_root = File.join(File.dirname(web), 'newest-reader')
      host.define_singleton_method(:portal_serving_store_path?) do |path|
        [runtime, paired, web, primary, successor_root, newest, replacement_reader,
         updated_reader_root, previous_reader_root, retained_reader_root, newest_reader_root].include?(path)
      end
      File.write(primary_marker, JSON.generate(previous_writer))
      newest_writer = successor.merge('previousPrimaryPackage' => successor_root,
                                      'reader' => File.join(newest_reader_root, 'bin/snajpagent'))
      newest_viewer = updated_viewer.merge('primaryPackage' => newest)
      File.write(newest_marker, JSON.generate(newest_writer))
      File.write(web_marker, JSON.generate(newest_viewer))

      host.send(:run_selected_portal, ['fixture'])
      assert_equal(File.join(web, 'bin/workspace-portal'), execution.first)
      assert_equal(File.join(newest, 'bin/dev-session'), execution.fetch(execution.index('--dev-session') + 1))
      expected = execution.dup
      expected.insert(expected.index('--compatible-serving') + 1, *composer_options)
      execution.clear
      host.send(:run_selected_portal, ['fixture', *composer_options])
      assert_equal(expected, execution)
      assert_equal([runtime, newest], host.send(:dispatch_serving_packages, entry, 'attach'))
      assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, 'archive', managed_lifecycle: true))
      assert_snajpagent_start_dispatch(host, paths, runtime, web)
      host.define_singleton_method(:package_root) { newest }
      assert_equal([runtime, newest], host.send(:dispatch_serving_packages, entry, 'start', managed_start: true))
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture', *composer_options]) }
      host.define_singleton_method(:package_root) { web }
      execution.clear

      {
        primary_marker => [previous_writer.merge('previousPrimaryPackage' => newest), previous_writer.merge('pairedPackage' => web)],
        newest_marker => [newest_writer.merge('reader' => newest_viewer.fetch('reader')), newest_writer.merge('reader' => previous_reader)],
        successor_marker => [successor.merge('previousPrimaryPackage' => web)]
      }.each do |marker, invalid_declarations|
        original = File.read(marker)
        invalid_declarations.each do |invalid|
          File.write(marker, JSON.generate(invalid))
          assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
          assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture', *composer_options]) }
        end
        File.write(marker, original)
      end
      FileUtils.ln_sf(File.join(successor_root, 'bin/dev-session'), paths.fetch(:cli))
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture', *composer_options]) }
      FileUtils.ln_sf(cli, paths.fetch(:cli))
      assert_equal(paths.fetch(:candidate), File.readlink(paths.fetch(:link)))

      rebased = make_package(File.dirname(paired), 'rebased')
      rebased_unit = File.join(rebased, 'share/dev-workspace/portal-serving', paths.fetch(:unit))
      FileUtils.mkdir_p(File.dirname(rebased_unit))
      FileUtils.cp(unit, rebased_unit)
      rebased_marker = File.join(rebased, 'share/dev-workspace/portal-serving.json')
      rebased_reader_root = File.join(File.dirname(web), 'rebased-reader')
      previous_store_path = host.method(:portal_serving_store_path?)
      host.define_singleton_method(:portal_serving_store_path?) do |path|
        [rebased, rebased_reader_root].include?(path) || previous_store_path.call(path)
      end
      rebased_writer = newest_writer.merge('previousPrimaryPackage' => newest,
                                           'reader' => File.join(rebased_reader_root, 'bin/snajpagent'))
      rebased_viewer = newest_viewer.merge('primaryPackage' => rebased)
      File.write(rebased_marker, JSON.generate(rebased_writer))
      File.write(web_marker, JSON.generate(rebased_viewer))
      links = paths.values_at(:profile, :link, :cli)
      targets = links.map { |link| File.readlink(link) }
      expected = ordinary.dup
      expected[expected.index('--dev-session') + 1] = File.join(rebased, 'bin/dev-session')
      [[], *intake_option_sets].each do |options|
        argv = expected.dup
        argv.insert(argv.index('--compatible-serving') + 1, *options)
        host.send(:run_selected_portal, ['fixture', *options])
        assert_equal(argv, execution)
        execution.clear
      end
      assert_equal([runtime, rebased], host.send(:dispatch_serving_packages, entry, 'attach'))
      assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, 'worktree'))

      recovery = make_package(File.dirname(paired), 'recovered-own')
      before_recovery = host.method(:portal_serving_store_path?)
      host.define_singleton_method(:portal_serving_store_path?) do |path|
        path == recovery || before_recovery.call(path)
      end
      File.write(web_marker, JSON.generate(rebased_viewer.merge('recoveryPackage' => recovery)))
      assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, 'attach'))
      assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, 'start', managed_start: true))
      assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, 'archive', managed_lifecycle: true))
      assert_equal([runtime, runtime], host.send(:dispatch_serving_packages, entry.merge('name' => 'other'), 'attach'))
      attach = []
      host.define_singleton_method(:exec_with_workspace) do |_entry, command, *args, environment:|
        attach.replace([command, args, environment])
      end
      attach_argv = %w[attach session --as-is --member implementer0]
      assert_equal(0, host.run('dev-session', ['--workspace', 'fixture', *attach_argv]))
      command, args, = attach
      assert_equal(File.join(web, 'libexec/workspace-portal/dev-session'), command)
      assert_equal(attach_argv, args.drop(args.index('--') + 1))
      assert_equal(runtime, args.fetch(args.index('--expected-host-generation') + 1))
      assert_equal(paths.fetch(:profile), args.fetch(args.index('--host-profile') + 1))
      assert_equal(host.send(:profile_link_token), args.fetch(args.index('--expected-host-profile-token') + 1))
      assert_equal(File.join(paths.fetch(:state), 'transition.lock'), args.fetch(args.index('--transition-lock') + 1))
      host.send(:run_selected_portal, ['fixture'])
      assert_equal(expected, execution)
      execution.clear
      host_root = File.join(File.dirname(paired), 'recovery-host')
      with_recovery = host.method(:portal_serving_store_path?)
      host.define_singleton_method(:portal_serving_store_path?) { |path| path == host_root || with_recovery.call(path) }
      update_host = File.join(host_root, 'bin/workspace-snajpagent-update-host')
      File.write(web_marker, JSON.generate(rebased_viewer.merge('recoveryPackage' => recovery, 'updateHost' => update_host)))
      assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, 'attach'))
      assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, 'start', managed_start: true))
      [
        rebased_viewer.merge('updateHost' => update_host),
        rebased_viewer.merge('recoveryPackage' => recovery, 'updateHost' => File.join(host_root, 'bin/workspace-snajpagent-host')),
        rebased_viewer.merge('recoveryPackage' => recovery, 'updateHost' => update_host, 'updatePackage' => recovery),
        rebased_writer.merge('updateHost' => update_host)
      ].each do |bad_declaration|
        File.write(web_marker, JSON.generate(bad_declaration))
        assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'attach') }
      end
      File.write(web_marker, JSON.generate(rebased_viewer.merge('recoveryPackage' => newest)))
      assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'attach') }
      File.write(web_marker, JSON.generate(rebased_viewer))
      assert_snajpagent_start_dispatch(host, paths, runtime, web)
      assert_viewer_service_and_lifecycle_dispatch(host, paths, runtime, web, entry)
      assert_marked_viewer_lifecycle_dispatch(host, paths, runtime, web, entry)
      host.define_singleton_method(:package_root) { rebased }
      assert_snajpagent_start_dispatch(host, paths, runtime, rebased)
      [[], *intake_option_sets].each do |options|
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture', *options]) }
      end
      host.define_singleton_method(:package_root) { web }

      next_app = make_package(File.dirname(paired), 'ordinary-successor')
      next_unit = File.join(next_app, 'share/dev-workspace/portal-serving', paths.fetch(:unit))
      FileUtils.mkdir_p(File.dirname(next_unit))
      FileUtils.cp(unit, next_unit)
      next_reader = File.join(File.dirname(web), 'ordinary-own-reader')
      store_path_before_new = host.method(:portal_serving_store_path?)
      host.define_singleton_method(:portal_serving_store_path?) do |path|
        [next_app, next_reader].include?(path) || store_path_before_new.call(path)
      end
      next_marker = File.join(next_app, 'share/dev-workspace/portal-serving.json')
      next_writer = rebased_writer.merge('previousPrimaryPackage' => rebased,
                                         'reader' => File.join(next_reader, 'bin/snajpagent'))
      next_viewer = rebased_viewer.merge('primaryPackage' => next_app)
      File.write(next_marker, JSON.generate(next_writer))
      File.write(web_marker, JSON.generate(next_viewer))
      next_argv = expected.dup
      next_argv[next_argv.index('--dev-session') + 1] = File.join(next_app, 'bin/dev-session')
      host.send(:run_selected_portal, ['fixture'])
      assert_equal(next_argv, execution)
      execution.clear
      assert_equal([runtime, next_app], host.send(:dispatch_serving_packages, entry, 'attach'))
      assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, 'worktree'))
      assert_snajpagent_start_dispatch(host, paths, runtime, web)
      host.define_singleton_method(:package_root) { next_app }
      assert_snajpagent_start_dispatch(host, paths, runtime, next_app)
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      host.define_singleton_method(:package_root) { web }
      File.write(web_marker, JSON.generate(next_viewer.merge('recoveryPackage' => recovery, 'updateHost' => update_host)))
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'attach') }
      recovery_pair = File.join(recovery, 'share/dev-workspace/snajpagent-recovery-pair.json')
      FileUtils.mkdir_p(File.dirname(recovery_pair))
      File.write(recovery_pair, JSON.generate({
        'schema' => 2, 'sources' => [successor_root, primary], 'reader' => rebased_viewer.fetch('reader')
      }))
      host.send(:run_selected_portal, ['fixture'])
      assert_equal(next_argv, execution)
      execution.clear
      assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, 'attach'))
      assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, 'start', managed_start: true))
      [
        next_viewer.merge('recoveryPackage' => recovery),
        next_viewer.merge('recoveryPackage' => rebased, 'updateHost' => update_host)
      ].each do |bad_declaration|
        File.write(web_marker, JSON.generate(bad_declaration))
        assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'attach') }
      end
      File.write(web_marker, JSON.generate(next_viewer))
      File.write(primary_marker, JSON.generate(previous_writer.merge('previousPrimaryPackage' => next_app)))
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      File.write(primary_marker, JSON.generate(previous_writer))
      assert_equal(targets, links.map { |link| File.readlink(link) })

      successor_of_s = make_package(File.dirname(paired), 'ordinary-successor-of-s')
      successor_unit = File.join(successor_of_s, 'share/dev-workspace/portal-serving', paths.fetch(:unit))
      FileUtils.mkdir_p(File.dirname(successor_unit))
      FileUtils.cp(unit, successor_unit)
      successor_of_s_marker = File.join(successor_of_s, 'share/dev-workspace/portal-serving.json')
      successor_of_s_writer = next_writer.merge('previousPrimaryPackage' => next_app)
      File.write(successor_of_s_marker, JSON.generate(successor_of_s_writer))
      store_path_before_successor = host.method(:portal_serving_store_path?)
      host.define_singleton_method(:portal_serving_store_path?) do |path|
        path == successor_of_s || store_path_before_successor.call(path)
      end
      pins_path = File.join(web, 'share/dev-workspace/portal-serving-ordinary-predecessors.json')
      pin = {'app' => next_app, 'writerSHA256' => 'a' * 64, 'boundFailedDirect' => true}
      File.write(pins_path, JSON.generate([pin]))
      headed_viewer = next_viewer.merge('primaryPackage' => successor_of_s)
      File.write(web_marker, JSON.generate(headed_viewer))
      successor_argv = next_argv.dup
      successor_argv[successor_argv.index('--dev-session') + 1] = File.join(successor_of_s, 'bin/dev-session')
      host.send(:run_selected_portal, ['fixture'])
      assert_equal(successor_argv, execution)
      execution.clear
      assert_snajpagent_start_dispatch(host, paths, runtime, web)

      update_target = make_package(File.dirname(web), 'update-target')
      FileUtils.cp(File.join(update_target, 'bin/workspace-portal'), File.join(update_target, 'bin/dev-session'))
      update_marker = File.join(update_target, 'share/dev-workspace/snajpagent-update.json')
      FileUtils.mkdir_p(File.dirname(update_marker))
      File.write(update_marker, JSON.generate('schema' => 2, 'sources' => [newest], 'reader' => rebased_viewer.fetch('reader')))
      with_ordinary = host.method(:portal_serving_store_path?)
      host.define_singleton_method(:portal_serving_store_path?) { |path| path == update_target || with_ordinary.call(path) }
      update_viewer = headed_viewer.merge('updatePackage' => update_target, 'updateHost' => update_host)
      File.write(web_marker, JSON.generate(update_viewer))
      host.send(:run_selected_portal, ['fixture'])
      assert_equal(successor_argv, execution)
      execution.clear
      assert_snajpagent_start_dispatch(host, paths, runtime, web)
      host.define_singleton_method(:package_root) { update_target }
      assert_nil(host.send(:update_owner_dispatch, entry))
      File.write(update_marker, JSON.generate('schema' => 3, 'primary' => successor_of_s, 'sources' => [next_app],
                                              'reader' => rebased_viewer.fetch('reader')))
      host.define_singleton_method(:update_portal_package) { |_path| web }
      assert_equal(web, host.send(:update_owner_dispatch, entry))
      assert_raises(DevWorkspaceHost::Error) { host.send(:update_owner_dispatch, entry.merge('root' => '/crossed')) }
      link = File.join(File.dirname(web_marker), 'snajpagent-update-target')
      File.write(web_marker, JSON.generate(update_viewer.merge('updatePackage' => next_app)))
      File.symlink(update_target, link)
      assert_equal(web, host.send(:update_owner_dispatch, entry))
      File.unlink(link)
      File.symlink(newest, link)
      assert_raises(DevWorkspaceHost::Error) { host.send(:update_owner_dispatch, entry) }
      File.unlink(link)
      current = File.join(File.dirname(web_marker), 'snajpagent-update-current')
      File.symlink(update_target, current)
      assert_equal(web, host.send(:update_owner_dispatch, entry))
      File.write(web_marker, JSON.generate(update_viewer.merge('updatePackage' => newest)))
      assert_raises(DevWorkspaceHost::Error) { host.send(:update_owner_dispatch, entry) }
      File.unlink(current)
      selected = File.join(File.dirname(web_marker), 'portal-serving-selected.json')
      target = File.join(File.dirname(web_marker), 'snajpagent-update-selected')
      File.write(selected, JSON.generate(update_viewer.merge('updatePackage' => next_app)))
      File.symlink(update_target, target)
      assert_equal(web, host.send(:update_owner_dispatch, entry))
      File.unlink(target)
      assert_raises(DevWorkspaceHost::Error) { host.send(:update_owner_dispatch, entry) }
      File.unlink(selected)
      latest = File.join(File.dirname(web_marker), 'portal-serving-latest.json')
      live = File.join(File.dirname(web_marker), 'portal-serving-live.json')
      File.write(latest, JSON.generate(update_viewer.merge('primaryPackage' => newest)))
      File.write(live, JSON.generate(update_viewer))
      assert_equal(web, host.send(:update_owner_dispatch, entry))
      viewer_marker = File.join(File.dirname(web_marker), 'portal-serving-viewer.json')
      File.write(viewer_marker, JSON.generate(update_viewer))
      File.write(live, JSON.generate(update_viewer.merge('primaryPackage' => newest)))
      assert_equal(web, host.send(:update_owner_dispatch, entry))
      active = File.join(File.dirname(web_marker), 'portal-serving-active.json')
      File.write(active, JSON.generate(update_viewer))
      File.write(viewer_marker, JSON.generate(update_viewer.merge('primaryPackage' => newest)))
      assert_equal(web, host.send(:update_owner_dispatch, entry))
      primary_viewer_marker = File.join(File.dirname(web_marker), 'portal-serving-primary.json')
      File.write(primary_viewer_marker, JSON.generate(update_viewer))
      File.write(active, JSON.generate(update_viewer.merge('primaryPackage' => newest)))
      assert_equal(web, host.send(:update_owner_dispatch, entry))
      room_marker = File.join(File.dirname(web_marker), 'portal-serving-room.json')
      File.write(room_marker, JSON.generate(update_viewer))
      File.write(primary_viewer_marker, JSON.generate(update_viewer.merge('primaryPackage' => newest)))
      assert_equal(web, host.send(:update_owner_dispatch, entry))
      join_marker = File.join(File.dirname(web_marker), 'portal-serving-join.json')
      File.write(join_marker, JSON.generate(update_viewer))
      File.write(room_marker, JSON.generate(update_viewer.merge('primaryPackage' => newest)))
      assert_equal(web, host.send(:update_owner_dispatch, entry))
      replay_marker = File.join(File.dirname(web_marker), 'portal-serving-replay.json')
      File.write(replay_marker, JSON.generate(update_viewer))
      File.write(join_marker, JSON.generate(update_viewer.merge('primaryPackage' => newest)))
      assert_equal(web, host.send(:update_owner_dispatch, entry))
      File.unlink(replay_marker)
      assert_raises(DevWorkspaceHost::Error) { host.send(:update_owner_dispatch, entry) }
      File.unlink(join_marker)
      assert_raises(DevWorkspaceHost::Error) { host.send(:update_owner_dispatch, entry) }
      File.unlink(room_marker)
      assert_raises(DevWorkspaceHost::Error) { host.send(:update_owner_dispatch, entry) }
      File.unlink(primary_viewer_marker)
      assert_raises(DevWorkspaceHost::Error) { host.send(:update_owner_dispatch, entry) }
      File.unlink(active)
      assert_raises(DevWorkspaceHost::Error) { host.send(:update_owner_dispatch, entry) }
      File.unlink(viewer_marker)
      assert_raises(DevWorkspaceHost::Error) { host.send(:update_owner_dispatch, entry) }
      File.unlink(live)
      assert_raises(DevWorkspaceHost::Error) { host.send(:update_owner_dispatch, entry) }
      File.unlink(latest)
      [update_viewer.merge('updatePackage' => next_app), update_viewer.merge('primaryPackage' => newest)].each do |bad|
        File.write(web_marker, JSON.generate(bad))
        assert_raises(DevWorkspaceHost::Error) { host.send(:update_owner_dispatch, entry) }
      end
      File.write(web_marker, JSON.generate(update_viewer))
      host.define_singleton_method(:package_root) { web }
      assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, 'worktree'))
      update = %w[restart session --backend snajpagent --update]
      retry_receipt = 'a' * 64
      update_retry = %w[restart session --backend=snajpagent --update] + ["--retry=#{retry_receipt}"]
      host.define_singleton_method(:exec_with_workspace) do |_entry, command, *args, environment:|
        attach.replace([command, args, environment])
      end
      [update, [*update, '--status'], update_retry, attach_argv].each do |argv|
        assert_equal(0, host.run('dev-session', ['--workspace', 'fixture', *argv]))
        command, args, environment = attach
        assert_equal(File.join(web, 'libexec/workspace-portal/dev-session'), command)
        assert_equal(argv, args.drop(args.index('--') + 1))
        assert_equal(runtime, args.fetch(args.index('--expected-host-generation') + 1))
        assert_equal(paths.fetch(:profile), args.fetch(args.index('--host-profile') + 1))
        assert_equal(host.send(:profile_link_token), args.fetch(args.index('--expected-host-profile-token') + 1))
        assert_equal(File.join(paths.fetch(:state), 'transition.lock'), args.fetch(args.index('--transition-lock') + 1))
        assert_equal(host.instance_variable_get(:@config), environment.fetch('DEV_WORKSPACES_CONFIG'))
      end
      [
        update_viewer.merge('updatePackage' => next_app),
        update_viewer.merge('updatePackage' => newest),
        update_viewer.merge('recoveryPackage' => recovery),
        update_viewer.merge('updateHost' => File.join(host_root, 'bin/workspace-snajpagent-host'))
      ].each do |invalid|
        File.write(web_marker, JSON.generate(invalid))
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      end
      File.write(web_marker, JSON.generate(update_viewer))
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:dispatch_serving_packages, entry.merge('root' => '/crossed'), 'restart', managed_update: :recover)
      end
      FileUtils.ln_sf(File.join(successor_of_s, 'bin/dev-session'), paths.fetch(:cli))
      assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch, ['--workspace', 'fixture', *update_retry], 'dev-session') }
      FileUtils.ln_sf(cli, paths.fetch(:cli))

      # Withdrawing the offer leaves receipt status and exact Retry on the
      # matched ordinary viewer. It does not give a new offer to profile A.
      File.write(web_marker, JSON.generate(headed_viewer.merge('updatePackage' => update_target)))
      assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch, ['--workspace', 'fixture', *update], 'dev-session') }
      assert_equal([runtime, web], host.send(:dispatch_serving_packages, entry, 'attach'))
      File.write(web_marker, JSON.generate(headed_viewer))
      assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch, ['--workspace', 'fixture', *update], 'dev-session') }
      [[*update, '--status'], update_retry].each do |argv|
        attach.clear
        assert_equal(0, host.run('dev-session', ['--workspace', 'fixture', *argv]))
        command, args, = attach
        assert_equal(File.join(web, 'libexec/workspace-portal/dev-session'), command)
        assert_equal(argv, args.drop(args.index('--') + 1))
      end
      assert_nil(host.send(:snajpagent_update_intent, %w[restart session --backend snajpagent -- --update]))
      assert_nil(host.send(:snajpagent_update_intent, %w[restart session --backend codex --update]))
      assert_equal([runtime, runtime], host.send(:dispatch_serving_packages, entry, 'restart'))
      assert_equal([runtime, successor_of_s], host.send(:dispatch_serving_packages, entry, 'attach'))
      File.write(web_marker, JSON.generate(rebased_viewer.merge('recoveryPackage' => recovery, 'updateHost' => update_host)))
      %i[start recover].each do |intent|
        assert_raises(DevWorkspaceHost::Error) do
          host.send(:dispatch_serving_packages, entry, 'restart', managed_update: intent)
        end
      end
      File.write(web_marker, JSON.generate(headed_viewer))

      [pin.merge('app' => rebased), pin.merge('writerSHA256' => 'wrong')].each do |wrong_pin|
        File.write(pins_path, JSON.generate([wrong_pin]))
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      end
      File.write(pins_path, JSON.generate([pin, pin]))
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      File.write(pins_path, JSON.generate([pin]))
      File.write(next_marker, JSON.generate(next_writer.merge('reader' => rebased_viewer.fetch('reader'))))
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      File.write(next_marker, JSON.generate(next_writer))
      File.unlink(pins_path)
      assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture']) }
      File.write(web_marker, JSON.generate(rebased_viewer))

      extra = make_package(File.dirname(paired), 'extra-predecessor')
      extra_unit = File.join(extra, 'share/dev-workspace/portal-serving', paths.fetch(:unit))
      FileUtils.mkdir_p(File.dirname(extra_unit))
      FileUtils.cp(unit, extra_unit)
      File.write(File.join(extra, 'share/dev-workspace/portal-serving.json'), JSON.generate(previous_writer))
      rebased_store_path = host.method(:portal_serving_store_path?)
      host.define_singleton_method(:portal_serving_store_path?) { |path| path == extra || rebased_store_path.call(path) }
      {
        rebased_marker => [rebased_writer.merge('previousPrimaryPackage' => paired),
                          rebased_writer.merge('reader' => newest_writer.fetch('reader'))],
        newest_marker => [newest_writer.merge('workspaceName' => 'other'),
                          newest_writer.merge('pairedPackage' => runtime),
                          newest_writer.merge('reader' => rebased_viewer.fetch('reader')),
                          newest_writer.merge('reader' => successor.fetch('reader')),
                          newest_writer.merge('reader' => File.join(runtime, 'bin/snajpagent'))],
        successor_marker => [successor.merge('previousPrimaryPackage' => rebased)],
        primary_marker => [previous_writer.merge('previousPrimaryPackage' => extra)],
        web_marker => [rebased_viewer.merge('primaryPackage' => paired),
                       rebased_viewer.merge('reader' => File.join(primary, 'bin/snajpagent'))]
      }.each do |marker, invalid_declarations|
        original = File.read(marker)
        invalid_declarations.each do |invalid|
          File.write(marker, JSON.generate(invalid))
          assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture', *composer_options]) }
          assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'start', managed_start: true) }
        end
        File.write(marker, original)
      end
      missing_middle = File.read(newest_marker)
      File.unlink(newest_marker)
      assert_raises(Errno::ENOENT) { host.send(:run_selected_portal, ['fixture', *composer_options]) }
      assert_raises(Errno::ENOENT) { host.send(:dispatch_serving_packages, entry, 'start', managed_start: true) }
      File.write(newest_marker, missing_middle)
      links.zip([rebased, rebased_unit, File.join(newest, 'bin/dev-session')], targets).each do |link, invalid, target|
        File.unlink(link)
        File.symlink(invalid, link)
        assert_raises(DevWorkspaceHost::Error) { host.send(:run_selected_portal, ['fixture', *send_options]) }
        assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'start', managed_start: true) }
        File.unlink(link)
        File.symlink(target, link)
      end
      assert_equal(targets, links.map { |link| File.readlink(link) })

      host.define_singleton_method(:serving_declaration_present?) { false }
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:dispatch, %w[--workspace fixture start sample --backend snajpagent], 'dev-session')
      end
      assert_empty(execution)
      assert_empty(commands)
    end
  end

  private def assert_successor_viewer_worktree_dispatch(host, paths, runtime, viewer, writer, entry)
    links = paths.values_at(:profile, :link, :cli)
    targets = links.map { |path| File.readlink(path) }
    host_env = host.instance_variable_get(:@env)
    owner_home = host.instance_variable_get(:@home)
    tool_home = paths.fetch(:workspace)
    with_tool_home = host.clone
    with_tool_home.instance_variable_set(:@env, host_env.merge('HOME' => tool_home, 'DEV_WORKSPACE_HOST_HOME' => owner_home))
    dispatched = []
    with_tool_home.define_singleton_method(:exec_with_workspace) do |_entry, command, *args, environment:|
      dispatched.replace([command, args, environment])
    end
    argv = %w[worktree add 2026-06-06-fixture sample --as-is]
    assert_equal(0, with_tool_home.run('dev-session', ['--workspace', 'fixture', *argv]))
    command, args, environment = dispatched
    assert_equal(File.join(viewer, 'libexec/workspace-portal/dev-session'), command)
    assert_equal(argv, args.drop(args.index('--') + 1))
    assert_equal(runtime, args.fetch(args.index('--expected-host-generation') + 1))
    assert_equal(paths.fetch(:profile), args.fetch(args.index('--host-profile') + 1))
    assert_equal(host.send(:profile_link_token), args.fetch(args.index('--expected-host-profile-token') + 1))
    assert_equal(File.join(runtime, 'bin/workspace-portal'), args.fetch(args.index('--portal-command') + 1))
    assert_equal(File.join(paths.fetch(:state), 'transition.lock'), args.fetch(args.index('--transition-lock') + 1))
    assert_equal([tool_home, owner_home, host_env.fetch('DEV_WORKSPACES_CONFIG'), 'fixture'],
      environment.values_at('HOME', 'DEV_WORKSPACE_HOST_HOME', 'DEV_WORKSPACES_CONFIG', 'DEV_WORKSPACE_NAME'))

    writer_host = host.clone
    writer_host.define_singleton_method(:package_root) { writer }
    assert_equal([runtime, writer], writer_host.send(:dispatch_serving_packages, entry, 'worktree'))
    assert_equal([runtime, runtime], host.send(:dispatch_serving_packages, entry.merge('name' => 'other'), 'worktree'))
    %w[current status communication].each do |ordinary|
      assert_equal([runtime, runtime], host.send(:dispatch_serving_packages, entry, ordinary))
    end
    assert_equal(targets, links.map { |path| File.readlink(path) })
  end

  private def assert_marked_viewer_lifecycle_dispatch(host, paths, runtime, viewer, entry)
    dispatch = []
    host.define_singleton_method(:exec_with_workspace) do |_entry, command, *args, environment:|
      dispatch.replace([command, args, environment])
    end
    environment = host.instance_variable_get(:@env)
    marker = 'DEV_WORKSPACE_PAIRED_MANAGED_LIFECYCLE'
    environment[marker] = '1'
    %w[archive delete revive].each do |operation|
      argv = [operation, 'session', '--as-is', '--portal-authorized']
      argv += ['--portal-operation-id', 'a' * 64] unless operation == 'revive'
      assert_equal(0, host.run('dev-session', ['--workspace', 'fixture', *argv]))
      command, args, env = dispatch
      assert_equal(File.join(viewer, 'libexec/workspace-portal/dev-session'), command)
      assert_equal(argv, args.drop(args.index('--') + 1))
      assert_equal('1', env.fetch(marker))
      assert_equal(runtime, args.fetch(args.index('--expected-host-generation') + 1))
      assert_equal(paths.fetch(:profile), args.fetch(args.index('--host-profile') + 1))
      assert_equal(host.send(:profile_link_token), args.fetch(args.index('--expected-host-profile-token') + 1))
      assert_equal(File.join(paths.fetch(:state), 'transition.lock'), args.fetch(args.index('--transition-lock') + 1))
    end
    dispatch.clear
    assert_equal(1, host.run('dev-session', %w[--workspace fixture archive session --as-is]))
    assert_equal(1, host.run('dev-session', %w[--workspace fixture service list session --portal-authorized]))
    assert_empty(dispatch)
    assert_raises(DevWorkspaceHost::Error) do
      host.send(:dispatch_serving_packages, entry.merge('name' => 'other'), 'archive', managed_lifecycle: true)
    end
    paths.values_at(:link, :cli).each do |path|
      target = File.readlink(path)
      File.unlink(path)
      assert_raises(DevWorkspaceHost::Error) do
        host.send(:dispatch_serving_packages, entry, 'archive', managed_lifecycle: true)
      end
      File.symlink(target, path)
    end
  ensure
    environment.delete(marker)
  end

  def test_non_serving_recovery_owner_uses_exact_prior_and_guarded_worker_routes
    with_portal_serving_fixture(fresh: true) do |fixture, paths, _commands|
      runtime = File.realpath(paths.fetch(:profile))
      prior = paths.fetch(:serving)
      root = paths.fetch(:workspace)
      owner = make_package(File.dirname(prior), 'recovery-owner')
      companion = File.join(File.dirname(prior), 'guarded-service-companion')
      prior_unit = paths.fetch(:candidate)
      prior_cli = File.join(prior, 'bin/dev-session')
      File.symlink(RbConfig.ruby, prior_cli)
      File.symlink(prior_unit, paths.fetch(:link))
      File.unlink(paths.fetch(:cli))
      File.symlink(prior_cli, paths.fetch(:cli))
      declaration_path = File.join(prior, 'share/dev-workspace/portal-serving.json')
      declaration = {
        'schema' => 1, 'workspaceName' => 'fixture', 'workspaceRoot' => root,
        'runtimeRoot' => runtime, 'reader' => '', 'freshManagedNew' => true
      }
      File.write(declaration_path, JSON.generate(declaration))
      owner_tools = File.join(owner, 'libexec/workspace-portal')
      prior_link = File.join(owner_tools, 'recovery-prior-b')
      companion_link = File.join(owner_tools, 'recovery-companion')
      File.symlink(prior, prior_link)
      File.symlink(companion, companion_link)
      File.write(File.join(owner, 'share/dev-workspace/snajpagent-recovery-pair.json'), '{}')
      FileUtils.mkdir_p(File.join(companion, 'libexec'))
      guarded = File.join(companion, 'libexec/a-service-writer-cli')
      File.symlink(RbConfig.ruby, guarded)
      selection = File.join(companion, 'libexec/selection.json')
      expected = {'runtime' => runtime, 'workspaceName' => 'fixture', 'workspaceRoot' => root}
      File.write(selection, JSON.generate(expected))

      host = DevWorkspaceHost::Host.new(env: fixture.instance_variable_get(:@env))
      host.define_singleton_method(:package_root) { owner }
      host.define_singleton_method(:portal_serving_store_path?) { |path| [runtime, prior, owner, companion].include?(path) }
      host.define_singleton_method(:codex_version) { |_command| '1.2.3' }
      host.define_singleton_method(:find_command) { |_command| '/fixture/bin/tmux' }
      dispatch = []
      host.define_singleton_method(:exec_with_workspace) do |_entry, command, *args, environment:|
        dispatch.replace([command, args, environment])
      end
      host.define_singleton_method(:exec) { |*args| dispatch.replace(args) }
      service = %w[--workspace fixture service run session --as-is --name preview -- /bin/false]
      scan = %w[--workspace=fixture auto-archive scan --dry-run --json]
      assert_equal(0, host.run('dev-session', service.dup))
      command, args, environment = dispatch
      assert_equal(File.join(owner_tools, 'dev-session'), command)
      assert_equal(service.drop(2), args.drop(args.index('--') + 1))
      assert_equal(runtime, args.fetch(args.index('--expected-host-generation') + 1))
      assert_equal(host.instance_variable_get(:@config), environment.fetch('DEV_WORKSPACES_CONFIG'))
      assert_equal(0, host.run('dev-session', scan.dup))
      assert_equal(guarded, dispatch.first)
      assert_equal(runtime, dispatch[1].fetch(dispatch[1].index('--expected-host-generation') + 1))
      assert_equal(scan.drop(1), dispatch[1].drop(dispatch[1].index('--') + 1))
      assert_equal(0, host.run('dev-session', %w[--workspace fixture current --as-is]))
      assert_equal([prior_cli, '--workspace', 'fixture', 'current', '--as-is'], dispatch)
      dispatch.clear
      assert_equal(1, host.run('dev-session', %w[--workspace fixture start example --backend snajpagent]))
      assert_empty(dispatch)

      paths.values_at(:profile, :link, :cli).each do |path|
        original = File.readlink(path)
        File.unlink(path)
        File.symlink(owner, path)
        assert_equal(1, host.run('dev-session', service.dup))
        assert_equal(1, host.run('dev-session', scan.dup))
        assert_empty(dispatch)
        File.unlink(path)
        File.symlink(original, path)
      end
      File.write(declaration_path, JSON.generate(declaration.merge('workspaceRoot' => '/crossed')))
      assert_equal(1, host.run('dev-session', service.dup))
      assert_empty(dispatch)
      File.write(declaration_path, JSON.generate(declaration))
      File.write(selection, JSON.generate(expected.merge('workspaceRoot' => '/crossed')))
      assert_equal(1, host.run('dev-session', scan.dup))
      assert_empty(dispatch)
      File.write(selection, JSON.generate(expected))
      File.unlink(prior_link)
      assert_equal(1, host.run('dev-session', service.dup))
      assert_empty(dispatch)
    end
  end

  private def assert_guarded_own_service_and_scan(host, paths, runtime, own, entry)
    dispatch = []
    host.define_singleton_method(:exec_with_workspace) do |_entry, command, *args, environment:|
      dispatch.replace([command, args, environment])
    end
    host.define_singleton_method(:system_env!) do |environment, command, *args, pass_fds:|
      dispatch.replace([command, args, environment, pass_fds])
    end

    stock = File.join(runtime, 'libexec/workspace-portal/dev-session')
    guarded = File.join(own, 'libexec/workspace-portal/a-service-writer-cli')
    scan = %w[--workspace=fixture auto-archive scan --dry-run --json]
    assert_equal(0, host.run('dev-session', scan.dup))
    assert_equal(stock, dispatch.first)
    _, stock_args, stock_env = dispatch
    assert_equal([runtime, runtime], host.send(:dispatch_serving_packages, entry, 'service'))

    File.symlink(RbConfig.ruby, guarded)
    service = %w[--workspace fixture service run session --as-is --name preview -- /bin/false]
    assert_equal(0, host.run('dev-session', service.dup))
    command, args, environment = dispatch
    assert_equal(File.join(own, 'libexec/workspace-portal/dev-session'), command)
    assert_equal(service.drop(2), args.drop(args.index('--') + 1))
    assert_equal(runtime, args.fetch(args.index('--expected-host-generation') + 1))
    assert_equal(host.instance_variable_get(:@config), environment.fetch('DEV_WORKSPACES_CONFIG'))

    assert_equal(0, host.run('dev-session', scan.dup))
    assert_equal([guarded, stock_args, stock_env], dispatch)
    host.send(:with_transition_lock, File::LOCK_EX) do |file|
      env = host.instance_variable_get(:@env)
      env['DEV_WORKSPACE_TRANSITION_LOCK_FD'] = file.fileno.to_s
      assert_equal(0, host.run('dev-session', scan.dup))
      command, args, environment, descriptors = dispatch
      assert_equal(guarded, command)
      assert_equal(stock_args.dup.insert(stock_args.index('--'), '--transition-lock-fd', file.fileno.to_s), args)
      assert_equal([file.fileno], descriptors.map(&:fileno))
      assert_equal(stock_env.merge('DEV_WORKSPACE_TRANSITION_LOCK_FD' => file.fileno.to_s), environment)
    ensure
      env.delete('DEV_WORKSPACE_TRANSITION_LOCK_FD')
    end

    [%w[auto-archive status], %w[current]].each do |argv|
      assert_equal(0, host.run('dev-session', ['--workspace', 'fixture', *argv]))
      assert_equal(stock, dispatch.first)
    end
    assert_raises(DevWorkspaceHost::Error) do
      host.send(:dispatch_serving_packages, entry.merge('root' => '/crossed'), 'service')
    end
    env = host.instance_variable_get(:@env)
    env['DEV_WORKSPACE_PAIRED_MANAGED_LIFECYCLE'] = '1'
    assert_equal(1, host.run('dev-session', scan.dup))
    assert_equal(1, host.run('dev-session', service.dup))
    env.delete('DEV_WORKSPACE_PAIRED_MANAGED_LIFECYCLE')
    paths.values_at(:profile, :link, :cli).each do |path|
      target = File.readlink(path)
      File.unlink(path)
      File.symlink(own, path)
      dispatch.clear
      assert_equal(1, host.run('dev-session', service.dup))
      assert_equal(1, host.run('dev-session', scan.dup))
      assert_empty(dispatch)
      File.unlink(path)
      File.symlink(target, path)
    end
    File.unlink(guarded)
    File.symlink(File.join(own, 'missing-companion'), guarded)
    dispatch.clear
    assert_equal(1, host.run('dev-session', scan.dup))
    assert_empty(dispatch)
  ensure
    File.unlink(guarded) if guarded && File.symlink?(guarded)
  end

  private def assert_viewer_service_and_lifecycle_dispatch(host, paths, runtime, viewer, entry)
    dispatch = []
    host.define_singleton_method(:exec_with_workspace) do |_entry, command, *args, environment:|
      dispatch.replace([command, args, environment])
    end
    before = paths.values_at(:profile, :link, :cli).map { |path| File.readlink(path) }
    token = host.send(:profile_link_token)
    [
      %w[tasks session --as-is],
      %w[service list session --as-is --json],
      %w[service run session --as-is --name preview -- /bin/false],
      %w[service stop session --as-is --id 6d5bdc90-2385-4ba0-8d81-4c54b497847d],
      %w[archive session --as-is], %w[delete session --as-is], %w[revive session --as-is]
    ].each do |argv|
      assert_equal(0, host.run('dev-session', ['--workspace', 'fixture', *argv]))
      command, args, environment = dispatch
      assert_equal(File.join(viewer, 'libexec/workspace-portal/dev-session'), command)
      assert_equal(argv, args.drop(args.index('--') + 1))
      assert_equal(runtime, args.fetch(args.index('--expected-host-generation') + 1))
      assert_equal(paths.fetch(:profile), args.fetch(args.index('--host-profile') + 1))
      assert_equal(token, args.fetch(args.index('--expected-host-profile-token') + 1))
      assert_equal(File.join(runtime, 'bin/workspace-portal'), args.fetch(args.index('--portal-command') + 1))
      assert_equal(File.join(paths.fetch(:state), 'transition.lock'), args.fetch(args.index('--transition-lock') + 1))
      assert_equal(host.instance_variable_get(:@env).fetch('DEV_WORKSPACES_CONFIG'), environment.fetch('DEV_WORKSPACES_CONFIG'))
    end
    assert_equal([runtime, runtime], host.send(:dispatch_serving_packages, entry.merge('name' => 'other'), 'service'))
    assert_equal([runtime, runtime], host.send(:dispatch_serving_packages, entry, 'auto-archive'))
    File.unlink(paths.fetch(:cli))
    assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'service') }
    assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'archive') }
    File.symlink(before.last, paths.fetch(:cli))
    assert_equal(before, paths.values_at(:profile, :link, :cli).map { |path| File.readlink(path) })
  end

  private def assert_report_pair_dispatch(host, paths, runtime, viewer)
    env = host.instance_variable_get(:@env)
    prior_home = env['DEV_WORKSPACE_HOST_HOME']
    owner_home = host.instance_variable_get(:@home)
    env['DEV_WORKSPACE_HOST_HOME'] = owner_home
    dispatch = []
    host.define_singleton_method(:exec_with_workspace) do |_entry, command, *args, environment:|
      dispatch.replace([command, args, environment])
    end

    [
      %w[communication report-pair source --as-is --peer replacement],
      %w[communication allow source --as-is --request-stdin],
      %w[communication reply source --as-is --peer replacement --message-stdin],
      %w[communication send source --as-is --peer replacement --message-stdin],
      %w[communication revoke source --as-is --peer replacement]
    ].each do |argv|
      assert_equal(0, host.run('dev-session', ['--workspace', 'fixture', *argv]))
      command, args, environment = dispatch
      assert_equal(File.join(viewer, 'libexec/workspace-portal/dev-session'), command)
      assert_equal(argv, args.drop(args.index('--') + 1))
      assert_equal(runtime, args.fetch(args.index('--expected-host-generation') + 1))
      assert_equal(paths.fetch(:profile), args.fetch(args.index('--host-profile') + 1))
      assert_equal(owner_home, environment.fetch('DEV_WORKSPACE_HOST_HOME'))
      assert_equal(host.instance_variable_get(:@config), environment.fetch('DEV_WORKSPACES_CONFIG'))
    end
    assert_equal(0, host.run('dev-session', %w[--workspace fixture communication list source --as-is]))
    assert_equal(File.join(runtime, 'libexec/workspace-portal/dev-session'), dispatch.first)
  ensure
    prior_home.nil? ? env.delete('DEV_WORKSPACE_HOST_HOME') : env['DEV_WORKSPACE_HOST_HOME'] = prior_home
  end

  private def assert_codex_daybreak_dispatch(host, paths, runtime, viewer, paired)
    dispatch = []
    host.define_singleton_method(:exec_with_workspace) do |_entry, command, *args, environment:|
      dispatch.replace([command, args, environment])
    end
    owner_home = host.instance_variable_get(:@home)
    [%w[start sample --team-preset snapshot.json], %w[fork source sample]].each do |argv|
      args = argv + %w[--creation-receipt-id id --creation-evidence evidence]
      assert_equal(0, host.run('dev-session', ['--workspace', 'fixture', *args]))
      command, actual, = dispatch
      assert_equal(File.join(viewer, 'libexec/workspace-portal/dev-session'), command)
      assert_equal(args, actual.drop(actual.index('--') + 1))
      assert_equal(runtime, actual.fetch(actual.index('--expected-host-generation') + 1))
      refute_includes(actual, '--paired-codex-daybreak')
    end
    start = %w[--workspace fixture start sample --daybreak --team solo]
    assert_equal(0, host.run('dev-session', start.dup))
    command, args, environment = dispatch
    assert_equal(File.join(viewer, 'libexec/workspace-portal/dev-session'), command)
    assert_equal(start.drop(2), args.drop(args.index('--') + 1))
    assert_equal(File.join(runtime, 'bin/workspace-portal'), args.fetch(args.index('--portal-command') + 1))
    assert_equal(runtime, args.fetch(args.index('--expected-host-generation') + 1))
    assert_equal(host.send(:profile_link_token), args.fetch(args.index('--expected-host-profile-token') + 1))
    assert_equal(File.join(paths.fetch(:state), 'transition.lock'), args.fetch(args.index('--transition-lock') + 1))
    socket = File.join(host.instance_variable_get(:@runtime), 'fixture', 'portal.sock')
    assert_equal([socket, owner_home], args.slice(args.index('--paired-codex-daybreak') + 1, 2))
    refute(environment.key?('DEV_WORKSPACE_HOST_HOME'))
    [
      %w[--workspace fixture start sample --team solo],
      %w[--workspace fixture start sample --goal-file --daybreak --team solo],
      %w[--workspace fixture start sample --goal-f --d --te solo],
      %w[--workspace fixture start fixture-blue --daybreak --team lead_reviewed --model fixture-override --effort medium],
      %w[--workspace=fixture start sample --backend codex --provider openai --daybreak --team=lead_reviewed],
      %w[--workspace=fixture start sample --d --te=solo --ba=codex --p=openai --goal-f goal.txt],
      %w[--workspace=fixture start sample --DaY --TEAM=solo],
      %w[--workspace=fixture start sample -d --team solo --no-at]
    ].each do |argv|
      expected = argv.drop_while { |option| option != 'start' }
      assert_equal(0, host.run('dev-session', argv))
      assert_equal(command, dispatch.first)
      assert_equal(expected, dispatch.fetch(1).drop(dispatch.fetch(1).index('--') + 1))
    end
    assert_raises(DevWorkspaceHost::Error) do
      host.send(:dispatch_serving_packages, {'name' => 'other'}, 'start', paired_daybreak: true)
    end

    [
      %w[start sample --daybreak --model synthetic],
      %w[start sample --daybreak --team solo --backend pi],
      %w[start sample --daybreak --goal-file --team],
      %w[start sample --daybreak -- --team solo],
      %w[start sample --daybreak --team-preset snapshot.json],
      %w[start sample --da --te-p snapshot.json], %w[start sample --d --te-b token],
      %w[start sample --day --te solo --no-co],
      %w[start sample --d --te solo --ba=pi], %w[start sample --d --te solo --help],
      %w[start --team solo -- sample --da]
    ].each do |argv|
      assert_equal(0, host.run('dev-session', ['--workspace', 'fixture', *argv]))
      assert_equal(File.join(runtime, 'libexec/workspace-portal/dev-session'), dispatch.first)
      refute_includes(dispatch.fetch(1), '--paired-codex-daybreak')
    end

    incumbent = DevWorkspaceHost::Host.new(env: host.instance_variable_get(:@env))
    incumbent.define_singleton_method(:package_root) { paired }
    incumbent.define_singleton_method(:portal_serving_store_path?) { |path| [runtime, paired].include?(path) }
    incumbent.define_singleton_method(:codex_version) { |_command| '1.2.3' }
    incumbent.define_singleton_method(:exec_with_workspace) do |_entry, next_command, *argv, environment:|
      dispatch.replace([next_command, argv, environment])
    end
    assert_equal(0, incumbent.run('dev-session', start.dup))
    assert_equal(File.join(runtime, 'libexec/workspace-portal/dev-session'), dispatch.first)
    refute_includes(dispatch.fetch(1), '--paired-codex-daybreak')

    links = paths.values_at(:profile, :link, :cli)
    before = links.map { |path| File.readlink(path) }
    links.zip(before).each do |link, target|
      File.unlink(link)
      File.symlink(File.join(viewer, 'bin/dev-session'), link)
      dispatch.clear
      assert_equal(1, host.run('dev-session', start.dup))
      assert_empty(dispatch)
      File.unlink(link)
      File.symlink(target, link)
    end
    assert_equal(before, links.map { |path| File.readlink(path) })
  end

  private def assert_snajpagent_start_dispatch(host, paths, runtime, web)
    before = paths.values_at(:profile, :link, :cli).map { |path| File.readlink(path) }
    env = host.instance_variable_get(:@env)
    registry = env.delete('DEV_WORKSPACES_CONFIG')
    dispatch = []
    host.define_singleton_method(:exec_with_workspace) do |_entry, command, *args, environment:|
      dispatch.replace([command, args, environment])
    end

    [
      %w[start sample --team solo --backend snajpagent --goal-file request.txt --no-attach],
      %w[start sample --backend=snajpagent --request-id 0fcd8fa6-5a9a-4893-9eb3-136b5b28a454],
      %w[start --backend snajpagent --help],
      %w[start sample --backend snajpagent --backend codex],
      %w[start sample --backend codex --backend snajpagent],
      %w[start sample --exclusive --backend=snajpagent --backend=codex],
      %w[start sample --provider openai --backend=codex --backend=snajpagent]
    ].each do |argv|
      assert_equal(0, host.run('dev-session', ['--workspace', 'fixture', *argv]))
      command, args, environment = dispatch
      assert_equal(File.join(web, 'libexec/workspace-portal/dev-session'), command)
      assert_equal(argv, args.drop(args.index('--') + 1))
      assert_equal(runtime, args.fetch(args.index('--expected-host-generation') + 1))
      assert_equal(paths.fetch(:profile), args.fetch(args.index('--host-profile') + 1))
      assert_equal(File.join(runtime, 'bin/workspace-portal'), args.fetch(args.index('--portal-command') + 1))
      assert_equal(File.join(paths.fetch(:state), 'transition.lock'), args.fetch(args.index('--transition-lock') + 1))
      assert_equal(registry, environment.fetch('DEV_WORKSPACES_CONFIG'))
    end

    [
      %w[start sample], %w[start sample --no-codex], %w[start sample --backend codex],
      %w[start sample --backend pi --creation-phase prepare],
      %w[start --help], %w[start sample --back snajpagent], %w[start sample -- --backend=snajpagent],
      %w[start snajpagent --goal-file --backend], %w[start --goal-file --backend snajpagent],
      %w[start --goal-f --backend snajpagent],
      %w[_snajpagent-new-tracking sample --backend snajpagent]
    ].each do |argv|
      assert_equal(0, host.run('dev-session', ['--workspace=fixture', *argv]))
      command, args, environment = dispatch
      assert_equal(File.join(runtime, 'libexec/workspace-portal/dev-session'), command)
      assert_equal(argv, args.drop(args.index('--') + 1))
      refute(environment.key?('DEV_WORKSPACES_CONFIG'))
    end

    assert_raises(DevWorkspaceHost::Error) do
      host.send(:dispatch_serving_packages, {'name' => 'other'}, 'start', managed_start: true)
    end
    assert_equal(before, paths.values_at(:profile, :link, :cli).map { |path| File.readlink(path) })
  ensure
    env['DEV_WORKSPACES_CONFIG'] = registry
  end

  def test_portal_serving_restore_keeps_the_original_explicit_stock_link
    with_portal_serving_fixture do |host, paths, commands|
      original = 'workspace-portal@.service'
      File.symlink(original, paths.fetch(:link))
      host.send(:portal_serving, ['install'])
      assert_equal(paths.fetch(:candidate), File.readlink(paths.fetch(:link)))
      host.send(:portal_serving, ['install'])
      host.send(:portal_serving, ['restore'])
      assert_equal(original, File.readlink(paths.fetch(:link)))
      commands.clear
      host.send(:portal_serving, ['restore'])
      assert_empty(commands)
    end
  end

  def test_portal_serving_retry_restores_the_original_link_after_stock_start_fails
    with_portal_serving_fixture do |host, paths, _commands, service|
      original = './workspace-portal@.service'
      File.symlink(original, paths.fetch(:link))
      host.send(:portal_serving, ['install'])
      service[:stock_fails] = true
      assert_raises(DevWorkspaceHost::Error) { host.send(:portal_serving, ['restore']) }
      assert_equal(paths.fetch(:candidate), File.readlink(paths.fetch(:link)))
      assert_equal('active', service[:state])
      service[:stock_fails] = false
      host.send(:portal_serving, ['restore'])
      assert_equal(original, File.readlink(paths.fetch(:link)))
    end
  end

  def test_portal_serving_holds_if_the_original_link_record_is_missing
    with_portal_serving_fixture do |host, paths, commands|
      File.symlink(paths.fetch(:candidate), paths.fetch(:link))
      assert_match(/original workspace portal link/, assert_raises(DevWorkspaceHost::Error) {
        host.send(:portal_serving, ['restore'])
      }.message)
      assert_equal(paths.fetch(:candidate), File.readlink(paths.fetch(:link)))
      assert_empty(commands)
    end
  end

  def test_portal_serving_refuses_wrong_reader_or_generated_unit_before_stop
    with_portal_serving_fixture do |host, paths, commands, service|
      service[:pair_error] = true
      assert_raises(DevWorkspaceHost::Error) { host.send(:portal_serving, ['install']) }
      assert_empty(commands)
      assert_equal('active', service[:state])
      refute(File.symlink?(paths.fetch(:link)))

      service[:pair_error] = false
      File.open(paths.fetch(:candidate), 'a') { |unit| unit.write("Restart=no\n") }
      assert_match(/does not match/, assert_raises(DevWorkspaceHost::Error) { host.send(:portal_serving, ['install']) }.message)
      assert_empty(commands)
      assert_equal('active', service[:state])
    end
  end

  def test_portal_serving_failed_start_restores_exact_stock_link_and_readiness
    with_portal_serving_fixture do |host, paths, commands, service|
      old_target = 'workspace-portal@.service'
      File.symlink(old_target, paths.fetch(:link))
      service[:candidate_fails] = true
      assert_match(/did not become ready/, assert_raises(DevWorkspaceHost::Error) { host.send(:portal_serving, ['install']) }.message)
      assert_equal(old_target, File.readlink(paths.fetch(:link)))
      assert_equal('active', service[:state])
      assert_equal(%w[stop daemon-reload start stop daemon-reload start], commands.map { |args| args.fetch(2) })
      assert_equal(1, service.fetch(:ready_checks))
    end
  end

  def test_portal_serving_failed_start_preserves_absent_link_and_inactive_service
    with_portal_serving_fixture do |host, paths, commands, service|
      service[:state] = 'inactive'
      service[:candidate_fails] = true
      assert_raises(DevWorkspaceHost::Error) { host.send(:portal_serving, ['install']) }
      refute(File.symlink?(paths.fetch(:link)))
      assert_equal('inactive', service[:state])
      assert_equal(%w[daemon-reload start stop daemon-reload], commands.map { |args| args.fetch(2) })
    end
  end

  def test_portal_serving_restore_does_not_require_a_working_candidate_reader
    with_portal_serving_fixture do |host, paths, commands, service|
      host.send(:portal_serving, ['install'])
      commands.clear
      service[:pair_error] = true
      host.send(:portal_serving, ['restore'])
      refute(File.symlink?(paths.fetch(:link)))
      assert_equal(%w[stop daemon-reload start], commands.map { |args| args.fetch(2) })
    end
  end

  def test_portal_serving_checks_http_health_and_the_socket_peer
    with_portal_serving_fixture do |host, paths, _commands, _service|
      host.singleton_class.remove_method(:portal_serving_ready?)
      executable = File.realpath('/proc/self/exe')
      state = {'ActiveState' => 'active', 'MainPID' => Process.pid.to_s, 'ControlPID' => '0'}
      host.define_singleton_method(:portal_service_state) { |_unit| state }
      socket = File.join(File.dirname(paths.fetch(:profile)), 'ready.sock')
      UNIXServer.open(socket) do |listener|
        ready = Thread.new do
          ['503 Service Unavailable', '200 OK'].map do |status|
            client = listener.accept
            begin
              line = client.gets
              while (header = client.gets) && header != "\r\n"
                # Consume the request headers before answering.
              end
              client.write("HTTP/1.1 #{status}\r\nContent-Length: 0\r\n\r\n")
              line
            ensure
              client.close
            end
          end
        end
        begin
          refute(host.send(:portal_serving_ready?, paths.fetch(:unit), state, executable, socket))
          assert(host.send(:portal_serving_ready?, paths.fetch(:unit), state, executable, socket))
          assert_equal(["GET /healthz HTTP/1.1\r\n"] * 2, ready.value)
          wrong_pid = state.merge('MainPID' => Process.ppid.to_s)
          refute(host.send(:portal_serving_ready?, paths.fetch(:unit), wrong_pid, File.realpath("/proc/#{Process.ppid}/exe"), socket))
        ensure
          ready.kill
          ready.join
        end
      end
    end
  end

  def test_paired_close_new_shares_transition_and_excludes_reservation
    with_portal_serving_fixture(fresh: true) do |host, paths, commands|
      host.send(:portal_serving, ['install'])
      commands.clear
      state = paths.fetch(:state)
      serving = File.join(state, 'portal-serving')
      writer = Digest::SHA256.hexdigest(paths.fetch(:serving))
      closed = File.join(serving, "fixture-#{writer}.closed")

      File.open(File.join(state, 'transition.lock'), File::RDONLY) do |transition|
        assert(transition.flock(File::LOCK_SH | File::LOCK_NB))
        File.open(File.join(serving, 'fixture.lock'), File::RDONLY) do |reservation|
          assert(reservation.flock(File::LOCK_SH | File::LOCK_NB))
          error = assert_raises(DevWorkspaceHost::Error) do
            Timeout.timeout(2) { host.send(:portal_serving, ['close-new']) }
          end
          assert_match(/serving change is already in progress/, error.message)
          refute(File.exist?(closed))
        end
        Timeout.timeout(2) { host.send(:portal_serving, ['close-new']) }
        assert(File.file?(closed))
      end
      assert_empty(commands)
    end
  end

  def test_fresh_portal_serving_keeps_cli_route_after_closing_intake
    with_portal_serving_fixture(fresh: true) do |host, paths, commands|
      original = File.readlink(paths.fetch(:profile))
      entry = {'name' => 'fixture', 'root' => paths.fetch(:workspace)}
      paired_cli = File.join(paths.fetch(:serving), 'bin/dev-session')
      stock_cli = File.join(paths.fetch(:profile), 'bin/dev-session')
      original_unit = './workspace-portal@.service'
      File.symlink(original_unit, paths.fetch(:link))
      assert_raises(DevWorkspaceHost::Error) { host.send(:dispatch_serving_packages, entry, 'list') }
      host.send(:portal_serving, ['install'])
      assert_equal(paired_cli, File.readlink(paths.fetch(:cli)))
      assert_equal([original, original], host.send(:dispatch_serving_packages, entry, 'status'))
      assert_equal([original, original], host.send(:dispatch_serving_packages, entry.merge('name' => 'other'), 'archive'))
      assert_equal([original, original], host.send(:dispatch_serving_packages, entry.merge('name' => 'other'), 'list'))
      assert_equal([original, paths.fetch(:serving)], host.send(:dispatch_serving_packages, entry, 'archive'))
      assert_equal([original, paths.fetch(:serving)], host.send(:dispatch_serving_packages, entry, 'list'))
      commands.clear
      host.send(:portal_serving, ['close-new'])
      assert_empty(commands)
      writer = Digest::SHA256.hexdigest(paths.fetch(:serving))
      intake = File.join(paths.fetch(:state), 'portal-serving', "fixture-#{writer}")
      assert(File.file?("#{intake}.closed"))
      host.send(:portal_serving, ['install'])
      assert_empty(commands)
      assert(File.file?("#{intake}.closed"))
      assert_equal([original, paths.fetch(:serving)], host.send(:dispatch_serving_packages, entry, 'revive'))
      assert_equal([original, paths.fetch(:serving)], host.send(:dispatch_serving_packages, entry, 'list'))

      host.define_singleton_method(:require_no_paired_writer_references!) { |*_args| raise DevWorkspaceHost::Error, 'required' }
      assert_raises(DevWorkspaceHost::Error) { host.send(:portal_serving, ['restore']) }
      assert_empty(commands)
      assert_equal(paired_cli, File.readlink(paths.fetch(:cli)))
      host.define_singleton_method(:require_no_paired_writer_references!) do |_declaration, _transition|
        File.open(File.join(paths.fetch(:state), 'transition.lock'), File::RDONLY) do |probe|
          raise 'restore inventory did not hold the exclusive transition' if probe.flock(File::LOCK_SH | File::LOCK_NB)
        end
      end
      host.send(:portal_serving, ['restore'])
      assert_equal(original_unit, File.readlink(paths.fetch(:link)))
      assert_equal(stock_cli, File.readlink(paths.fetch(:cli)))
      assert_equal(original, File.readlink(paths.fetch(:profile)))
      refute(File.exist?("#{intake}.ready"))
      assert(File.file?("#{intake}.closed"))
    end
  end

  def test_fresh_portal_serving_resumes_after_start_without_readiness
    %w[daemon-reload start].each do |interrupted|
      with_portal_serving_fixture(fresh: true) do |host, paths, commands, service|
        runtime = File.readlink(paths.fetch(:profile))
        writer = paths.fetch(:serving)
        state = File.join(paths.fetch(:state), 'portal-serving')
        ready = File.join(state, "fixture-#{Digest::SHA256.hexdigest(writer)}.ready")
        service[:interrupt_command] = interrupted

        assert_raises(Interrupt) { host.send(:portal_serving, ['install']) }
        assert_equal(interrupted == 'start' ? 'active' : 'inactive', service[:state])
        assert_equal(paths.fetch(:candidate), File.readlink(paths.fetch(:link)))
        assert_equal(File.join(writer, 'bin/dev-session'), File.readlink(paths.fetch(:cli)))
        refute(File.exist?(ready))
        assert_equal(0, service[:ready_checks])
        File.open(File.join(state, 'fixture.lock'), File::RDONLY) do |lock|
          assert(lock.flock(File::LOCK_SH | File::LOCK_NB))
        end

        commands.clear
        host.send(:portal_serving, ['install'])
        assert_equal(interrupted == 'start' ? [] : %w[daemon-reload start], commands.map { |command| command.fetch(2) })
        assert_equal(1, service[:ready_checks])
        assert_equal(['fixture', paths.fetch(:workspace), runtime, writer, ''].join("\n"), File.binread(ready))
        assert_equal(0o600, File.stat(ready).mode & 0o777)
      end
    end
  end

  def test_fresh_portal_serving_failed_start_restores_both_links
    with_portal_serving_fixture(fresh: true) do |host, paths, _commands, service|
      service[:candidate_fails] = true
      original_cli = File.readlink(paths.fetch(:cli))
      assert_match(/did not become ready/, assert_raises(DevWorkspaceHost::Error) { host.send(:portal_serving, ['install']) }.message)
      assert_equal(original_cli, File.readlink(paths.fetch(:cli)))
      refute(File.symlink?(paths.fetch(:link)))
      assert_equal('active', service[:state])
      assert_empty(Dir.glob(File.join(paths.fetch(:state), 'portal-serving', '*.ready')))
    end
  end

  private

  def with_portal_serving_fixture(fresh: false)
    Dir.mktmpdir('portal-serving-test') do |directory|
      runtime = make_package(directory, 'original')
      serving = make_package(directory, 'serving')
      root = make_workspace(directory, 'workspace')
      config = File.join(directory, 'config', 'registry.json')
      DevWorkspaceHost::Registry.new(config).register(
        name: 'fixture', root:, hostname: 'fixture.workspace.example.test', aliases: [], replace: false
      )
      environment = install_source_profile(host_environment(directory, config:), package: runtime)
      stock = File.join(runtime, 'share/systemd/user/workspace-portal@.service')
      FileUtils.mkdir_p(File.dirname(stock))
      FileUtils.cp(File.expand_path('../../nix/systemd/workspace-portal@.service', __dir__), stock)
      units = File.join(directory, '.config/systemd/user')
      FileUtils.mkdir_p(units)
      File.symlink(stock, File.join(units, 'workspace-portal@.service'))
      other = File.join(units, 'workspace-portal@other.service')
      File.symlink(stock, other)
      unit = 'workspace-portal@fixture.service'
      candidate = File.join(serving, 'share/dev-workspace/portal-serving', unit)
      FileUtils.mkdir_p(File.dirname(candidate))
      launcher = File.join(serving, 'bin/workspace-portal-serving')
      File.write(candidate, File.read(stock).sub('%h/.local/state/dev-workspaces/profile/bin/workspace-host run-portal %i',
                                               "#{launcher} run-selected-portal %i"))
      link = File.join(units, unit)
      declaration = {'workspaceName' => 'fixture', 'workspaceRoot' => root, 'runtimeRoot' => runtime}
      declaration['freshManagedNew'] = true if fresh
      cli = File.join(directory, 'bin/dev-session')
      FileUtils.mkdir_p(File.dirname(cli))
      File.symlink(File.join(environment.fetch('DEV_WORKSPACES_PROFILE'), 'bin/dev-session'), cli)
      commands = []
      service = {state: 'active', ready_checks: 0}
      host = DevWorkspaceHost::Host.new(env: environment)
      host.define_singleton_method(:package_root) { serving }
      host.define_singleton_method(:portal_serving_declaration) { |**| [declaration, unit, candidate, link] }
      host.define_singleton_method(:serving_declaration_present?) { true }
      host.define_singleton_method(:portal_service_state) do |requested|
        raise 'foreign service' unless requested == unit
        {'ActiveState' => service.fetch(:state), 'MainPID' => service[:state] == 'active' ? '1' : '0', 'ControlPID' => '0'}
      end
      host.define_singleton_method(:capture!) do |*arguments|
        expected = [File.join(serving, 'bin/workspace-portal'), 'portal-serving-check', 'fixture', root, runtime]
        raise 'foreign preflight' unless arguments == expected
        raise DevWorkspaceHost::Error, 'unqualified history reader' if service[:pair_error]
      end
      host.define_singleton_method(:portal_serving_ready?) do |_unit, state, executable, _socket|
        next false unless state.fetch('ActiveState') == 'active'

        service[:ready_checks] += 1
        executable == service[:executable]
      end
      host.define_singleton_method(:system!) do |*arguments|
        commands << arguments
        service[:state] = 'inactive' if arguments[2] == 'stop'
        interrupted = service[:interrupt_command] == arguments[2]
        service.delete(:interrupt_command) if interrupted
        unless arguments[2] == 'start'
          raise Interrupt if interrupted
          next
        end

        File.open(File.join(environment.fetch('DEV_WORKSPACES_STATE'), 'transition.lock'), File::RDONLY) do |lock|
          raise 'profile transition admitted during portal serving selection' if lock.flock(File::LOCK_EX | File::LOCK_NB)
          raise 'portal startup cannot acquire its shared transition lock' unless lock.flock(File::LOCK_SH | File::LOCK_NB)
        end
        File.open(File.join(environment.fetch('DEV_WORKSPACES_STATE'), 'portal-serving', 'fixture.lock'), File::RDONLY) do |lock|
          raise 'fresh intake could use the pair before portal readiness' if lock.flock(File::LOCK_SH | File::LOCK_NB)
        end
        selected = File.symlink?(link) && File.readlink(link) == candidate
        failed = selected ? service[:candidate_fails] : service[:stock_fails]
        service[:state] = failed ? 'failed' : 'active'
        service[:executable] = File.join(selected ? serving : runtime, 'bin/workspace-portal')
        raise Interrupt if interrupted
      end
      yield host, {profile: environment.fetch('DEV_WORKSPACES_PROFILE'), state: environment.fetch('DEV_WORKSPACES_STATE'),
                   workspace: root, serving:, cli:, other:, unit:, candidate:, link:}, commands, service
    end
  end
end
