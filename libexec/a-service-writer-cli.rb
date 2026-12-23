# frozen_string_literal: true

require_relative 'a-service-writer'
load File.join(AServiceWriter::RUNTIME, 'libexec/workspace-portal/.dev-session-wrapped')

module WorkspaceSessionServices
  class AServiceWriterStore < Store
    private

    # Keep this identical to the bound A Store except for the directory mode guard.
    def write(path, data)
      bytes = JSON.generate(data) + "\n"
      limit = path == @files[:prelude] ? 64 * 1024 : MAX_BYTES
      raise Error, 'service state exceeds its size limit' if bytes.bytesize > limit
      parent = File.dirname(path)
      missing = []
      cursor = parent
      until File.directory?(cursor)
        missing << cursor
        cursor = File.dirname(cursor)
      end
      FileUtils.mkdir_p(parent, mode: 0o700)
      raise Error, 'service state directory is a symlink' unless File.realpath(parent) == parent
      stat = File.stat(parent)
      raise Error, 'service state directory has another owner' unless stat.uid == Process.euid
      # Reapplying the same mode emits an attribute event on a watched directory.
      File.chmod(0o700, parent) unless (stat.mode & 0o7777) == 0o700
      missing.reverse_each { |directory| fsync_directory(File.dirname(directory)) }
      file = Tempfile.new(['.session-services-', '.tmp'], parent)
      begin
        file.chmod(0o600)
        file.write(bytes)
        file.flush
        file.fsync
        File.rename(file.path, path)
        fsync_directory(parent)
      ensure
        file.close!
      end
    end
  end
end

module AServiceWriter
  module RunnerServices
    def session_services(slug)
      WorkspaceSessionServices::AServiceWriterStore.new(
        workspace:, state_root: @workspace_state_root, slug:, runner: self
      )
    end
  end

  class CLI < DevSession::CLI
    private

    def parse_global_options
      super
      state = @env['DEV_WORKSPACES_STATE']
      unless AServiceWriter.command?(@argv) && @env['DEV_WORKSPACE_NAME'] == NAME && @workspace == ROOT &&
             @require_runtime && state && @transition_lock == File.join(state, 'transition.lock') &&
             @host_profile == File.expand_path(@env.fetch('DEV_WORKSPACES_PROFILE') { File.join(state, 'profile') }) &&
             @expected_host_generation == RUNTIME
        raise DevSession::Error, 'the guarded A command requires its bound workspace invocation'
      end

      validate_selected_generation!
    end

    def runner
      super.extend(RunnerServices)
    end
  end
end

exit AServiceWriter::CLI.new(ARGV).run
