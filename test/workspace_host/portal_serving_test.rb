# frozen_string_literal: true

require_relative '../support/workspace_host_test_case'

class WorkspaceHostTest < Minitest::Test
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

  private

  def with_portal_serving_fixture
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
      File.write(stock, '')
      units = File.join(directory, '.config/systemd/user')
      FileUtils.mkdir_p(units)
      File.symlink(stock, File.join(units, 'workspace-portal@.service'))
      other = File.join(units, 'workspace-portal@other.service')
      File.symlink(stock, other)
      unit = 'workspace-portal@fixture.service'
      candidate = File.join(serving, 'share/dev-workspace/portal-serving', unit)
      FileUtils.mkdir_p(File.dirname(candidate))
      File.write(candidate, '')
      link = File.join(units, unit)
      declaration = {'workspaceName' => 'fixture', 'workspaceRoot' => root, 'runtimeRoot' => runtime}
      commands = []
      host = DevWorkspaceHost::Host.new(env: environment)
      host.define_singleton_method(:package_root) { serving }
      host.define_singleton_method(:portal_serving_declaration) { [declaration, unit, candidate, link] }
      active = true
      host.define_singleton_method(:portal_service_state) do |requested|
        raise 'foreign service' unless requested == unit
        {'ActiveState' => active ? 'active' : 'inactive', 'MainPID' => active ? '1' : '0', 'ControlPID' => '0'}
      end
      host.define_singleton_method(:system!) do |*arguments|
        commands << arguments
        active = false if arguments[2] == 'stop'
        active = true if arguments[2] == 'start'
      end
      yield host, {profile: environment.fetch('DEV_WORKSPACES_PROFILE'), other:, unit:, candidate:, link:}, commands
    end
  end
end
