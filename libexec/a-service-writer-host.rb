# frozen_string_literal: true

require_relative 'a-service-writer'
load File.join(AServiceWriter::RUNTIME, 'libexec/.workspace-host-wrapped')

module AServiceWriter
  class Host < DevWorkspaceHost::Host
    def run(program, argv)
      return super if program == 'dev-session' ||
                      (program == 'workspace-host' && argv == ['run-auto-archive', NAME])

      @err.puts 'error: the A service writer accepts only service and automatic archive scans'
      1
    end

    private

    def dispatch(argv, program)
      command = argv.dup
      extract_workspace_option!(command)
      unless AServiceWriter.command?(command)
        raise DevWorkspaceHost::Error, 'the A service writer accepts only service and automatic archive scans'
      end

      super
    end

    def dev_session_invocation(entry, argv, transition_lock:, package: package_root, borrowed_transition: nil)
      unless entry.values_at('name', 'root') == [NAME, ROOT] && package == RUNTIME &&
             profile_selects_package?(RUNTIME)
        raise DevWorkspaceHost::Error, 'the A service writer workspace or runtime changed'
      end

      environment, _, arguments = super
      [environment, File.join(__dir__, 'a-service-writer-cli'), arguments]
    end
  end
end

exit AServiceWriter::Host.new.run(ENV['DEV_WORKSPACE_HOST_MODE'], ARGV.dup)
