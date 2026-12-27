# frozen_string_literal: true

require_relative 'workspace-cleanup-permissions'
require_relative 'workspace-session-services'

module DevSession
  # Archive owns this inventory. Delete and individual worktree commands retain
  # their older, deliberately narrower discovery and removal rules.
  class ArchiveCleanup
    # Explicit collaborator implemented by Runner. The inventory owner uses
    # only this interface plus workspace; it does not inspect Runner state or
    # dispatch arbitrary private methods. Tracking and runtime remain Runner's
    # authority, and registered branch proofs retain the existing fetch policy.
    module RunnerContext
      def archive_cleanup_capture(argv, **options)
        @command_runner.capture(argv, **options)
      end

      def archive_cleanup_remove!(common_dir, path, force: false)
        arguments = ['git', "--git-dir=#{common_dir}", 'worktree', 'remove']
        arguments += ['--force', '--force'] if force
        @command_runner.run(arguments + [path])
      end

      def archive_cleanup_recovery(slug, operation_id)
        workspace_id = "#{File.basename(workspace)}-#{Digest::SHA256.hexdigest(workspace)[0, 16]}"
        root = File.join(@workspace_state_root, 'archived-worktrees', workspace_id, slug, operation_id)
        @archive_recovery_instances ||= {}
        @archive_recovery_instances[root] ||= ArchiveRecovery.new(
          root, worktrees_dir(slug), @command_runner,
          progress: ->(stage, path) { archive_progress!(slug, stage, path) }
        )
      end

      def archive_cleanup_repository(project)
        repository_common_dir(project)
      end

      def archive_cleanup_github_repository(origin)
        github_repository(origin)
      end

      def archive_cleanup_check_registration!(repository, common, path)
        validate_portal_repository_identity!(repository, common, path)
      end

      def archive_cleanup_branch_proof(repository, common, branch, default, allow_unpushed:)
        archive_branch_proof(repository, common, branch, default, allow_unpushed:)
      end

      def archive_cleanup_shared_master_retained?(repository, common, head, mode:)
        return false unless repository['project'] == 'workspace' &&
                            repository['branch'] == 'master' && repository['default_branch'] == 'master' &&
                            common == File.realpath(File.join(workspace, '.git'))

        # Archival itself and other sessions append tracking commits to master.
        refs = ['refs/heads/master']
        if mode == 'complete'
          fetch_archive_refs!(common, ['master'])
          refs << 'refs/remotes/origin/master'
        end
        refs.each do |ref|
          tip = resolve_commit(common, ref)
          _stdout, _stderr, status = @command_runner.capture(
            ['git', "--git-dir=#{common}", 'merge-base', '--is-ancestor', head, tip], allow_failure: true
          )
          unless status.success?
            raise Error, "shared workspace #{ref} no longer retains sealed HEAD #{head}"
          end
        end
        true
      end

      def archive_cleanup_manifest(slug)
        tracking = path_exists?(work_dir(slug)) ? work_dir(slug) : archive_dir(slug)
        load_portal_manifest(File.join(tracking, PORTAL_MANIFEST), required: false, passive_snajpagent: snajpagent_archive_selected?(slug))
      end

      def archive_cleanup_session(slug)
        session = cleanup_session(slug)
        session ? ensure_managed_session!(slug, session:) : nil
      end

      def archive_cleanup_source_digest(slug)
        tracking_tree_sha256(work_dir(slug))
      end

      def archive_cleanup_source_matches?(slug, digest)
        tracking_tree_matches?(work_dir(slug), digest)
      end

      def archive_cleanup_read_sidecar(path)
        read_private_json_object(path, 'archive cleanup sidecar', max_size: ArchiveCleanup::MAX_BYTES, mode: 0o600)
      end

      def archive_cleanup_prepare_storage!
        lifecycle_journal_root
      end

      def archive_cleanup_publish_binding(sidecar, &block)
        coordination_store.bind_lifecycle(workspace, sidecar.fetch('slug'), 'archive', sidecar.fetch('operation_id'), &block)
      end

      def archive_cleanup_check_tracking!(slug, journal, plan, heads)
        if path_exists?(work_dir(slug))
          verify_pending_archive_tracking!(slug, journal, plan, final_heads: heads)
        else
          verify_archived_tracking_tree!(slug, journal)
        end
      end

      def archive_cleanup_validate_pi!(capture, slug)
        pi_lifecycle_validate!(capture, slug)
      end

      def archive_cleanup_save_lifecycle!(journal)
        archive_cleanup_recovery(journal.fetch('slug'), journal.fetch('operation_id')).save_lifecycle!(journal)
      end

      def archive_cleanup_validate_snajpagent!(record, operation_id)
        unless snajpagent_archive_record?(record, operation_id:)
          raise Error, 'invalid managed snajpagent archive evidence'
        end
      end

      def archive_cleanup_check_completed!(slug, journal, recorded_retirement:)
        verify_committed_archive_tracking!(slug, journal)
        require_completed_archive_retirement!(slug, journal, recorded_retirement:)
      end
    end

    MAX_BYTES = 1024 * 1024
    SHA = /\A(?:[0-9a-f]{40}|[0-9a-f]{64})\z/
    DIGEST = /\A[0-9a-f]{64}\z/
    BINDING_KEYS = %w[workspace slug operation_id mode finalized_at target_tracking_sha256 retained_thread_id].freeze
    KEYS = (BINDING_KEYS + %w[schema sealed inventory_sha256 inventory completed]).freeze
    INVENTORY_KEYS = %w[worktrees containers proofs registered_heads tracking_identity source_sha256].freeze
    WORKTREE_KEYS = %w[path project common_dir common_identity admin_dir admin_identity identity head branch dirty removed].freeze
    PROOF_KEYS = %w[kind name project common_dir common_identity origin branch default_branch head ref tip initial_base_sha allow_unpushed].freeze

    # Structural input boundary shared with the reviewed migration plan. Actual
    # registration, checkout and ref proof remains discover/revalidate here.
    def self.discovery_shape?(inventory)
      identity = ->(value) { value.is_a?(Hash) && value.keys.sort == %w[dev ino] && value.values.all? { |part| part.is_a?(Integer) && part >= 0 } }
      relative = ->(value, empty = false) { value.is_a?(String) && (empty && value.empty? || !value.empty? && !value.start_with?('/') && !value.match?(/[[:cntrl:]]/) && value.split('/').none? { |part| part.empty? || %w[. .. .git].include?(part) }) }
      inventory.is_a?(Hash) && inventory.keys.sort == %w[containers worktrees] &&
        %w[worktrees containers].all? { |key| inventory[key].is_a?(Array) } &&
        inventory['worktrees'].all? { |record| record.is_a?(Hash) && record.keys.sort == WORKTREE_KEYS.sort &&
          relative.call(record['path']) && record['project'].is_a?(String) && record['project'].match?(/\A[A-Za-z0-9][A-Za-z0-9_-]*\z/) &&
          %w[common_dir admin_dir].all? { |key| record[key].is_a?(String) && record[key].start_with?('/') && !record[key].match?(/[[:cntrl:]]/) } &&
          %w[identity common_identity admin_identity].all? { |key| identity.call(record[key]) } && record['head'].is_a?(String) && record['head'].match?(SHA) &&
          (record['branch'].nil? || record['branch'].is_a?(String) && !record['branch'].empty? && !record['branch'].match?(/[[:cntrl:]]/)) &&
          record['dirty'] == false && [true, false].include?(record['removed']) } &&
        inventory['containers'].all? { |record| record.is_a?(Hash) && record.keys.sort == %w[identity path removed] && relative.call(record['path'], true) && identity.call(record['identity']) && [true, false].include?(record['removed']) } &&
        %w[worktrees containers].all? { |key| inventory[key].map { |record| record['path'] }.uniq.length == inventory[key].length }
    end

    def initialize(runner, slug)
      @runner = runner
      @slug = slug
      @workspace = runner.workspace
      @group = File.join(@workspace, 'worktrees', slug)
    end

    def path
      File.join(@workspace, 'worktrees', '.locks', "#{@slug}.archive-cleanup.json")
    end

    def load(journal: nil, operation_id: nil)
      return unless exists?(path)

      raise Error, "archive cleanup sidecar is a symlink: #{path}" if File.symlink?(path)
      # StrictJSONHash rejects duplicates while parsing persisted input. Work
      # with ordinary hashes afterward so progress can replace existing keys.
      sidecar = canonical(@runner.archive_cleanup_read_sidecar(path))
      validate!(sidecar)
      if operation_id && sidecar.fetch('operation_id') != operation_id
        raise Error, "session archive cleanup operation changed: #{@slug}"
      end
      match_journal!(sidecar, journal) if journal
      sidecar
    end

    def discover(clean: true, on_unmanaged: nil)
      discover_with_registrations(clean:, on_unmanaged:).first
    end

    def discover_with_registrations(clean:, on_unmanaged: nil)
      reject_symlink_components!(@group)
      directory_identity(@group) if exists?(@group)
      registrations = list_worktree_registrations
      candidates = group_registrations(registrations, allow_locked: !clean)
      paths = candidates.map { |record| record.fetch('path') }
      if paths.uniq.length != paths.length || paths.any? { |a| paths.any? { |b| a != b && a.start_with?(b + '/') } }
        raise Error, "duplicate or overlapping archive worktrees: #{@slug}"
      end
      worktrees = candidates.sort_by { |record| record.fetch('path') }.map do |record|
        inspect_checkout(record, clean:)
      end
      containers = []
      walk_containers(@group, worktrees.map { |record| absolute(record.fetch('path')) }, containers, on_unmanaged:) if exists?(@group)
      [{ 'worktrees' => worktrees, 'containers' => containers.sort_by { |record| record.fetch('path') } }, registrations]
    end
    private :discover_with_registrations

    # Read-only canonical discovery shared with legacy normalization. Aliases
    # are deduplicated by the same common-directory owner as cleanup.
    def repository_catalog
      canonical_repositories.map { |project, common| { 'project' => project, 'common_dir' => common } }
    end

    def prove(inventory, mode, operation_id: nil)
      return prove_explicit(inventory, operation_id) if mode == 'archived'

      manifest = current_manifest
      repositories = manifest&.fetch('repositories', []) || []
      if !manifest && mode == 'complete' && !inventory.fetch('worktrees').empty?
        raise Error, 'normalize legacy repository registrations before complete archival'
      end
      registered_heads = {}
      failures = []
      proofs = repositories.map do |repository|
        common = @runner.archive_cleanup_repository(repository.fetch('project'))
        checkout = inventory.fetch('worktrees').find { |record| record.fetch('path') == repository.fetch('name') }
        if checkout
          unless checkout.fetch('common_dir') == common && checkout.fetch('branch') == repository.fetch('branch')
            raise Error, "registered archive checkout changed: #{repository.fetch('name')}"
          end
          @runner.archive_cleanup_check_registration!(repository, common, absolute(checkout.fetch('path')))
        end
        proof = make_proof('registered', repository.fetch('name'), repository, common, mode,
                           allow_unpushed: !checkout.nil?)
        if checkout && checkout.fetch('head') != proof.fetch('head')
          raise Error, "registered checkout HEAD differs from branch: #{repository.fetch('name')}"
        end
        registered_heads[repository.fetch('name')] = proof.fetch('head')
        proof
      rescue Error, CommandError => e
        raise unless mode == 'complete'

        failures << "#{repository.fetch('project')}/#{repository.fetch('name')}: #{e.message.lines.first.to_s.strip}"
        nil
      end.compact
      inventory.fetch('worktrees').each do |checkout|
        next if repositories.any? { |repository| repository.fetch('name') == checkout.fetch('path') }

        common = checkout.fetch('common_dir')
        branch = checkout.fetch('branch')
        targets = integration_targets(common, repositories)
        default = if mode == 'complete'
                    select_integration_target(common, targets, checkout.fetch('head'), branch)
                  end
        kind = branch.nil? ? 'detached' : targets.include?(branch) ? 'default' : 'additional'
        repository = { 'project' => checkout.fetch('project'), 'branch' => branch, 'default_branch' => default }
        proof = make_proof(kind, checkout.fetch('path'), repository, common, mode,
                           head: checkout.fetch('head'), allow_unpushed: false)
        proofs << proof
      rescue Error, CommandError => e
        raise unless mode == 'complete'

        failures << "#{checkout.fetch('project')}/#{checkout.fetch('path')}: #{e.message.lines.first.to_s.strip}"
      end
      raise Error, "initiative cannot be completed:\n- #{failures.join("\n- ")}" unless failures.empty?

      inventory.merge('proofs' => proofs, 'registered_heads' => registered_heads)
    end

    def plan(inventory)
      manifest_names = (current_manifest&.fetch('repositories', []) || []).map { |repository| repository.fetch('name') }
      entries = inventory.fetch('worktrees').filter_map do |record|
        next if record.fetch('removed') || !manifest_names.include?(record.fetch('path'))

        { name: record.fetch('path'), path: absolute(record.fetch('path')), common_dir: record.fetch('common_dir') }
      end
      session = @runner.archive_cleanup_session(@slug)
      Runner::CleanupPlan.new(session:, entries:, unexpected: [])
    end

    def additional_features?(inventory, repositories)
      inventory.fetch('worktrees').any? do |record|
        branch = record.fetch('branch')
        branch && !integration_targets(record.fetch('common_dir'), repositories).include?(branch)
      end
    end

    def captured_binding(record)
      binding = record.slice(*BINDING_KEYS, *(record.key?('pi') ? ['pi'] : []))
      binding['codex_targets'] = WorkspaceCodexTargets.copy(record['codex_targets']) if record.key?('codex_targets')
      binding['snajpagent'] = canonical(record['snajpagent']) if record.key?('snajpagent')
      binding
    end

    def create(journal, inventory)
      if journal.fetch('mode') == 'archived'
        @runner.archive_cleanup_recovery(@slug, journal.fetch('operation_id')).capture!(inventory.fetch('worktrees'))
        @recovery_audited = true
      end
      source = source_path
      inventory = inventory.merge('tracking_identity' => directory_identity(source),
                                  'source_sha256' => @runner.archive_cleanup_source_digest(@slug))
      sidecar = captured_binding(journal).merge(
        'schema' => journal.key?('pi') ? 4 : (journal.key?('snajpagent') ? 5 : (journal.fetch('schema') >= 4 ? 3 : (journal.fetch('mode') == 'archived' ? 2 : 1))), 'sealed' => true, 'inventory' => inventory,
        'inventory_sha256' => inventory_digest(inventory), 'completed' => false
      )
      @runner.require_snajpagent_cohort_capacity!(sidecar, MAX_BYTES)
      @runner.archive_cleanup_prepare_storage!
      write(sidecar, create: true)
      sidecar
    end

    def match_journal!(sidecar, journal)
      heads = sidecar.fetch('mode') == 'complete' ? sidecar.fetch('inventory').fetch('registered_heads') : {}
      if sidecar.key?('pi') || journal.key?('pi')
        unless sidecar['pi'] && journal['pi'] && sidecar['pi'].reject { |key, _| key == 'terminal' } == journal['pi'].reject { |key, _| key == 'terminal' }
          raise Error, 'Pi archive capture changed'
        end
        sidecar['pi'] = journal['pi']
      end
      unless sidecar.key?('codex_targets') == journal.key?('codex_targets') && sidecar['codex_targets'] == journal['codex_targets'] &&
             sidecar.key?('snajpagent') == journal.key?('snajpagent') && sidecar['snajpagent'] == journal['snajpagent'] &&
             BINDING_KEYS.all? { |key| sidecar.fetch(key) == journal.fetch(key) } &&
             journal.fetch('proven_heads') == heads
        raise Error, "archive journal and cleanup sidecar disagree: #{@slug}"
      end
    end

    def verify_moved_tracking_directory!(sidecar, journal)
      match_journal!(sidecar, journal)
      if exists?(source_path) || directory_identity(archive_path) != sidecar.fetch('inventory').fetch('tracking_identity')
        raise Error, "archive tracking directory identity changed: #{@slug}"
      end
    end

    def prepared_journal(sidecar)
      raise Error, "completed archive cleanup cannot start another archive: #{@slug}" if sidecar.fetch('completed')

      inventory = sidecar.fetch('inventory')
      source = source_path
      unless !exists?(archive_path) && directory_identity(source) == inventory.fetch('tracking_identity') &&
             @runner.archive_cleanup_source_matches?(@slug, inventory.fetch('source_sha256')) &&
             inventory.fetch('worktrees').none? { |record| record.fetch('removed') } &&
             inventory.fetch('containers').none? { |record| record.fetch('removed') }
        raise Error, "prepared archive cleanup source changed: #{@slug}"
      end
      current = discover(clean: sidecar.fetch('mode') != 'archived')
      unless %w[worktrees containers].all? { |kind| current.fetch(kind) == inventory.fetch(kind) }
        raise Error, "prepared archive cleanup inventory changed: #{@slug}"
      end
      captured_binding(sidecar).merge(
        'schema' => sidecar.key?('pi') ? 5 : (sidecar.fetch('schema') == 5 ? 6 : (sidecar.fetch('schema') == 3 ? 4 : (sidecar.fetch('mode') == 'archived' ? 3 : 2))), 'phase' => 'prepared',
        'proven_heads' => sidecar.fetch('mode') == 'complete' ? inventory.fetch('registered_heads') : {}
      )
    end

    def revalidate!(sidecar, journal: nil)
      validate!(sidecar)
      match_journal!(sidecar, journal) if journal
      inventory = sidecar.fetch('inventory')
      current, registrations = discover_with_registrations(clean: sidecar.fetch('mode') != 'archived')
      %w[worktrees containers].each do |kind|
        expected = inventory.fetch(kind).to_h { |record| [record.fetch('path'), record] }
        actual = current.fetch(kind).to_h { |record| [record.fetch('path'), record] }
        additions = actual.keys - expected.keys
        raise Error, "archive cleanup entries were added: #{additions.join(', ')}" unless additions.empty?

        expected.each do |relative, record|
          if actual[relative]
            if record.fetch('removed') || actual.fetch(relative) != record.merge('removed' => false)
              raise Error, "archive cleanup identity changed or removed path reappeared: #{absolute(relative)}"
            end
          else
            if kind == 'worktrees'
              prove_absent!(record, registrations:)
            elsif exists?(absolute(relative))
              raise Error, "archive cleanup container changed: #{absolute(relative)}"
            end
            record['removed'] = true
          end
        end
      end
      inventory.fetch('proofs').each { |proof| reprove!(proof, sidecar.fetch('mode')) }
      if sidecar.fetch('mode') == 'archived' && !@recovery_audited
        recovery = @runner.archive_cleanup_recovery(@slug, sidecar.fetch('operation_id'))
        inventory.fetch('worktrees').each do |record|
          if record.fetch('removed')
            recovery.verify_saved!(record)
          else
            recovery.restore_cleanup_permissions!(record)
            recovery.verify_checkout!(record)
          end
        end
        @recovery_audited = true
      end
      tracking = exists?(source_path) ? source_path : archive_path
      unless directory_identity(tracking) == inventory.fetch('tracking_identity')
        raise Error, "archive tracking directory identity changed: #{@slug}"
      end
      @runner.archive_cleanup_check_tracking!(@slug, journal, plan(inventory), inventory.fetch('registered_heads')) if journal
      write(sidecar)
      sidecar
    end

    def remove!(sidecar, journal)
      revalidate!(sidecar, journal:)
      containers = sidecar.fetch('inventory').fetch('containers').reject { |record| record.fetch('removed') }
      WorkspaceCleanupPermissions.with_writable_directories(containers.map { |record| absolute(record.fetch('path')) }) do
        remove_entries!(sidecar, journal)
      end
    rescue WorkspaceCleanupPermissions::Error => e
      raise Error, e.message
    end

    def remove_entries!(sidecar, journal)
      inventory = sidecar.fetch('inventory')
      mode = sidecar.fetch('mode')
      proofs = inventory.fetch('proofs').to_h { |proof| [proof.fetch('name'), proof] }
      worktrees = inventory.fetch('worktrees').reject { |record| record.fetch('removed') }
      worktrees.each do |record|
        name = record.fetch('path')
        checkout = absolute(name)
        # Recheck the target under the session lock. Repeating discovery,
        # tracking projection and every Git proof here makes removal quadratic.
        current = inspect_checkout(record.merge('path' => checkout), clean: mode != 'archived')
        raise Error, "archive cleanup identity changed: #{checkout}" unless current == record

        reprove!(proofs.fetch(name), mode)
        if mode == 'archived'
          @runner.archive_cleanup_recovery(@slug, sidecar.fetch('operation_id')).verify_checkout!(record)
          @runner.archive_progress!(@slug, 'removing checkout', name)
        end
        WorkspaceCleanupPermissions.with_writable_directories([checkout], recursive: true) do
          if mode == 'archived'
            @runner.archive_cleanup_remove!(record.fetch('common_dir'), checkout, force: true)
          else
            @runner.archive_cleanup_remove!(record.fetch('common_dir'), checkout)
          end
        end
      end

      # Publish progress only after a fresh listing proves every absence.
      # On interruption the same reconciliation runs at the start of retry.
      revalidate!(sidecar, journal:) unless worktrees.empty?
      unless worktrees.all? { |record| record.fetch('removed') }
        raise Error, "archive worktree removal incomplete: #{@slug}"
      end

      inventory.fetch('containers').sort_by { |record| -record.fetch('path').count('/') - (record.fetch('path').empty? ? 0 : 1) }.each do |record|
        next if record.fetch('removed')

        directory = absolute(record.fetch('path'))
        reject_symlink_components!(directory)
        unless directory_identity(directory) == record.fetch('identity')
          raise Error, "archive cleanup container changed: #{directory}"
        end
        Dir.rmdir(directory)
        fsync_directory(File.dirname(directory))
      end
      revalidate!(sidecar, journal:)
    rescue Errno::ENOTEMPTY, Errno::EEXIST => e
      raise Error, "archive cleanup container is no longer empty: #{e.message}"
    end
    private :remove_entries!

    def complete!(sidecar, journal)
      revalidate!(sidecar, journal:)
      unless sidecar.fetch('inventory').values_at('worktrees', 'containers').flatten.all? { |record| record.fetch('removed') }
        raise Error, "archive cleanup remains unfinished: #{@slug}"
      end
      sidecar['completed'] = true
      write(sidecar)
    end

    def completed_journal(sidecar)
      raise Error, "archive cleanup is not completed: #{@slug}" unless sidecar.fetch('completed')

      captured_binding(sidecar).merge(
        'schema' => sidecar.key?('pi') ? 5 : (sidecar.fetch('schema') == 5 ? 6 : (sidecar.fetch('schema') == 3 ? 4 : (sidecar.fetch('mode') == 'archived' ? 3 : 2))), 'phase' => 'archived',
        'proven_heads' => sidecar.fetch('mode') == 'complete' ? sidecar.fetch('inventory').fetch('registered_heads') : {}
      )
    end

    def discard_completed!(sidecar, recorded_journal: nil)
      journal = completed_journal(sidecar)
      revalidate!(sidecar, journal:)
      if recorded_journal
        match_journal!(sidecar, recorded_journal)
        raise Error, 'archive retirement phases are unfinished' unless recorded_journal.fetch('phase') == 'archived'
      end
      @runner.archive_cleanup_check_completed!(@slug, journal, recorded_retirement: !recorded_journal.nil?)
      yield if block_given?
      File.unlink(path)
      fsync_directory(File.dirname(path))
    end

    private

    def prove_explicit(inventory, operation_id)
      raise Error, 'explicit archive requires an operation identity' unless operation_id&.match?(DIGEST)

      repositories = current_manifest&.fetch('repositories', []) || []
      registered_heads = {}
      proofs = []
      rows = inventory.fetch('worktrees').map do |record|
        repository = repositories.find { |item| item.fetch('name') == record.fetch('path') }
        registered_heads[repository.fetch('name')] = record.fetch('head') if repository
        [record.fetch('path'), record.fetch('project'), record.fetch('common_dir'), record.fetch('head'), record['branch'], repository]
      end
      repositories.each do |repository|
        next if inventory.fetch('worktrees').any? { |record| record.fetch('path') == repository.fetch('name') }

        begin
          common = @runner.archive_cleanup_repository(repository.fetch('project'))
          head = resolve_commit(common, "refs/heads/#{repository.fetch('branch')}")
          registered_heads[repository.fetch('name')] = head
          rows << [repository.fetch('name'), repository.fetch('project'), common, head, repository['branch'], repository]
        rescue Error, CommandError
          next
        end
      end
      rows.each do |name, project, common, head, branch, repository|
        ref = "refs/dev-session-archives/#{operation_id}/#{Digest::SHA256.hexdigest(name)}/head"
        git(['git', "--git-dir=#{common}", 'update-ref', ref, head])
        origin, = @runner.archive_cleanup_capture(['git', "--git-dir=#{common}", 'config', '--get', 'remote.origin.url'], allow_failure: true)
        proofs << {
          'kind' => repository ? 'registered' : branch ? 'additional' : 'detached',
          'name' => name, 'project' => project, 'common_dir' => common,
          'common_identity' => directory_identity(common), 'origin' => origin.strip,
          'branch' => branch, 'default_branch' => repository&.fetch('default_branch', nil),
          'head' => head, 'ref' => ref, 'tip' => head,
          'initial_base_sha' => repository&.fetch('initial_base_sha', nil), 'allow_unpushed' => false
        }
      end
      inventory.merge('proofs' => proofs, 'registered_heads' => registered_heads)
    end

    def source_path
      File.join(@workspace, 'work', @slug)
    end

    def archive_path
      File.join(@workspace, 'archive', @slug)
    end

    def fsync_directory(value)
      File.open(value, File::RDONLY) { |directory| directory.fsync }
    end

    def reject_symlink_components!(value)
      current = Pathname.new('/')
      Pathname.new(value).each_filename do |component|
        current = current.join(component)
        break unless exists?(current.to_s)
        raise Error, "archive cleanup path has a symlink component: #{current}" if File.symlink?(current)
      end
    end

    def git(argv)
      stdout, = @runner.archive_cleanup_capture(argv)
      stdout
    end

    def resolve_commit(common, ref)
      head = git(['git', "--git-dir=#{common}", 'rev-parse', '--verify', "#{ref}^{commit}"]).strip
      raise Error, "archive ref is not a commit: #{ref}" unless head.match?(SHA)
      head
    end

    def fetch_refs!(common, refs)
      git(['git', "--git-dir=#{common}", 'fetch', '--no-tags', 'origin',
           *refs.uniq.map { |ref| "+refs/heads/#{ref}:refs/remotes/origin/#{ref}" }])
    end

    def valid_part?(value)
      value.is_a?(String) && value.match?(SAFE_PART)
    end

    def timestamp?(value)
      return false unless value.is_a?(String) && value.match?(/\A\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})\z/)
      Time.iso8601(value)
      true
    end

    def exists?(value)
      File.exist?(value) || File.symlink?(value)
    end

    def absolute(relative)
      relative.empty? ? @group : File.join(@group, relative)
    end

    def below_group?(value)
      value.start_with?(@group + '/')
    end

    def directory_identity(value)
      stat = File.lstat(value)
      raise Error, "archive cleanup directory is not an owned plain directory: #{value}" unless stat.directory? && stat.uid == Process.euid

      { 'dev' => stat.dev, 'ino' => stat.ino }
    rescue Errno::ENOENT, Errno::ENOTDIR => e
      raise Error, "archive cleanup directory is unavailable: #{e.message}"
    end

    def canonical_repositories
      sources = Dir[File.join(@workspace, 'repos', '*.git')].sort.map do |source|
        [File.basename(source, '.git'), @runner.archive_cleanup_repository(File.basename(source, '.git'))]
      end
      _stdout, _stderr, status = @runner.archive_cleanup_capture(
        ['git', '-C', @workspace, 'rev-parse', '--is-inside-work-tree'], allow_failure: true
      )
      if status.success?
        sources << ['workspace', @runner.archive_cleanup_repository('workspace')]
      end
      sources.uniq { |_project, common| common }
    end

    # Keep every row, even when different repositories report the same path.
    # Only selected rows are checkout candidates; unrelated bare/locked rows
    # still belong in the listing but need no checkout validation.
    def list_worktree_registrations
      registrations = {}
      canonical_repositories.each do |project, common|
        project = project.dup.freeze
        common = common.dup.freeze
        output = git(['git', "--git-dir=#{common}", 'worktree', 'list', '--porcelain', '-z'])
        output.split("\0\0").each do |stanza|
          fields = stanza.split("\0")
          next if fields.empty?

          values = {}
          fields.each do |field|
            key, value = field.split(' ', 2)
            raise Error, "duplicate Git worktree field: #{key}" if values.key?(key)
            values[key] = value.freeze
          end
          raw_path = values.fetch('worktree') { raise Error, 'Git worktree registration has no path' }
          (registrations[File.expand_path(raw_path)] ||= []) << [project, common, values.freeze].freeze
        end
      end
      registrations.each_value(&:freeze).freeze
    end

    def group_registrations(registrations, allow_locked:)
      registrations.flat_map do |path, rows|
        next [] unless below_group?(path)

        rows.map { |row| validate_registration(path, row, allow_locked:) }
      end
    end

    def validate_registration(path, row, allow_locked:)
      project, common, values = row
      raw_path = values.fetch('worktree')
      unless raw_path == path && !raw_path.match?(/[[:cntrl:]]/)
        raise Error, "invalid archive worktree registration path: #{raw_path.inspect}"
      end
      if values.key?('locked') && !allow_locked || values.key?('prunable') || values.key?('bare')
        raise Error, "locked, prunable or missing archive worktree registration: #{raw_path}"
      end
      branch = values['branch']
      unless values['HEAD']&.match?(SHA) &&
             ((branch&.start_with?('refs/heads/') && !values.key?('detached')) ||
               (branch.nil? && values.key?('detached')))
        raise Error, "archive worktree has no shared branch or detached commit identity: #{raw_path}"
      end
      { 'path' => path, 'project' => project, 'common_dir' => common,
        'head' => values.fetch('HEAD'), 'branch' => branch&.delete_prefix('refs/heads/') }
    end

    def inspect_checkout(registration, clean:)
      checkout = registration.fetch('path')
      reject_symlink_components!(checkout)
      identity = directory_identity(checkout)
      top = git(['git', '-C', checkout, 'rev-parse', '--show-toplevel']).strip
      common = File.realpath(File.expand_path(git(['git', '-C', checkout, 'rev-parse', '--git-common-dir']).strip, checkout))
      admin = File.realpath(File.expand_path(git(['git', '-C', checkout, 'rev-parse', '--git-dir']).strip, checkout))
      git_file = File.join(checkout, '.git')
      unless top == checkout && common == registration.fetch('common_dir') &&
             File.dirname(admin) == File.join(common, 'worktrees') &&
             File.file?(git_file) && !File.symlink?(git_file) &&
             File.binread(git_file, 4097).strip == "gitdir: #{admin}" &&
             File.binread(File.join(admin, 'gitdir'), 4097).strip == git_file
        raise Error, "archive worktree Git administration does not match registration: #{checkout}"
      end
      head = git(['git', '-C', checkout, 'rev-parse', 'HEAD']).strip
      stdout, _stderr, status = @runner.archive_cleanup_capture(
        ['git', '-C', checkout, 'symbolic-ref', '--quiet', '--short', 'HEAD'], allow_failure: true
      )
      branch = status.success? ? stdout.strip : nil
      unless head == registration.fetch('head') && branch == registration.fetch('branch')
        raise Error, "archive worktree HEAD disagrees with registration: #{checkout}"
      end
      status_output, = @runner.archive_cleanup_capture(
        ['git', '-C', checkout, 'status', '--porcelain', '--untracked-files=all'], env: { 'GIT_OPTIONAL_LOCKS' => '0' }
      )
      dirty = !status_output.empty?
      raise Error, "worktree has uncommitted changes: #{checkout}" if clean && dirty

      registration.merge(
        'path' => checkout.delete_prefix(@group + '/'), 'identity' => identity,
        'common_identity' => directory_identity(common), 'admin_dir' => admin,
        'admin_identity' => directory_identity(admin), 'dirty' => dirty, 'removed' => false
      )
    end

    def walk_containers(directory, checkouts, containers, on_unmanaged: nil)
      return if checkouts.include?(directory)

      reject_symlink_components!(directory)
      relative = directory == @group ? '' : directory.delete_prefix(@group + '/')
      unless relative.empty? || valid_relative?(relative)
        raise Error, "invalid archive container path: #{directory}"
      end
      containers << { 'path' => relative, 'identity' => directory_identity(directory), 'removed' => false }
      Dir.children(directory).sort.each do |name|
        child = File.join(directory, name)
        if File.symlink?(child) || !File.directory?(child)
          if on_unmanaged
            on_unmanaged.call(child)
            next
          end
          raise Error, "archive worktree group contains unmanaged entries: #{child}"
        end
        walk_containers(child, checkouts, containers, on_unmanaged:)
      end
    end

    def current_manifest
      @runner.archive_cleanup_manifest(@slug)
    end

    # A registration's default_branch is its integration target. One canonical
    # repository can legitimately have work aimed at master and release branches.
    def integration_targets(common, repositories)
      targets = repositories.filter_map do |repository|
        repository.fetch('default_branch') if @runner.archive_cleanup_repository(repository.fetch('project')) == common
      end.uniq
      origin_default = origin_default_branch(common)
      return origin_default ? [origin_default] : [] if targets.empty?

      targets.sort_by { |target| [target == origin_default ? 0 : 1, target] }
    end

    def origin_default_branch(common)
      output, _stderr, status = @runner.archive_cleanup_capture(
        ['git', "--git-dir=#{common}", 'symbolic-ref', '--quiet', 'refs/remotes/origin/HEAD'], allow_failure: true
      )
      value = output.strip.delete_prefix('refs/remotes/origin/')
      value if status.success? && output.strip.start_with?('refs/remotes/origin/') && !value.empty?
    end

    def select_integration_target(common, targets, head, branch)
      raise Error, "archive repository has no recorded integration target: #{common}" if targets.empty?

      candidates = targets.include?(branch) ? [branch] : targets
      fetch_refs!(common, candidates)
      target = candidates.find { |candidate| ancestor?(common, head, resolve_commit(common, "refs/remotes/origin/#{candidate}")) }
      return target if target

      raise Error, "checkout head is not merged: #{branch || head} -> #{candidates.map { |candidate| "origin/#{candidate}" }.join(', ')}"
    end

    def make_proof(kind, name, repository, common, mode, head: nil, allow_unpushed:)
      branch = repository['branch']
      default = repository['default_branch']
      origin = git(['git', "--git-dir=#{common}", 'config', '--get', 'remote.origin.url']).strip
      if repository['github'] && @runner.archive_cleanup_github_repository(origin) != repository.fetch('github')
        raise Error, "archive origin identity changed: #{name}"
      end
      head ||= resolve_commit(common, "refs/heads/#{branch}")
      if branch && resolve_commit(common, "refs/heads/#{branch}") != head
        raise Error, "archive checkout HEAD differs from retained branch: #{name}"
      end
      if mode == 'complete'
        if %w[registered additional].include?(kind)
          proof = @runner.archive_cleanup_branch_proof(repository, common, branch, default, allow_unpushed:)
          unless proof.fetch(:local_head) == head && (!proof.fetch(:feature_remote) || proof.fetch(:remote_head) == head)
            raise Error, "local and origin feature heads disagree: #{name}"
          end
          tip = proof.fetch(:default_head)
        else
          fetch_refs!(common, [default])
          tip = resolve_commit(common, "refs/remotes/origin/#{default}")
        end
        unless ancestor?(common, head, tip)
          raise Error, "feature head is not merged: #{name}: #{branch || head} -> origin/#{default}"
        end
        ref = "refs/remotes/origin/#{default}"
      elsif branch
        ref = "refs/heads/#{branch}"
        tip = head
      else
        ref, tip = retained_ref(common, head)
        raise Error, "orphan detached archive checkout #{name} at #{head}; retain it explicitly before archival" unless ref
      end
      {
        'kind' => kind, 'name' => name, 'project' => repository.fetch('project'),
        'common_dir' => common, 'common_identity' => directory_identity(common), 'origin' => origin,
        'branch' => branch, 'default_branch' => default, 'head' => head, 'ref' => ref, 'tip' => tip,
        'initial_base_sha' => repository['initial_base_sha'], 'allow_unpushed' => allow_unpushed
      }
    end

    def ancestor?(common, head, tip)
      _stdout, _stderr, status = @runner.archive_cleanup_capture(
        ['git', "--git-dir=#{common}", 'merge-base', '--is-ancestor', head, tip], allow_failure: true
      )
      return true if status.success?
      return false if status.exitstatus == 1

      raise Error, "archive retained ancestry is unavailable: #{head} -> #{tip}"
    end

    def retained_ref(common, head)
      refs = git(['git', "--git-dir=#{common}", 'for-each-ref', '--format=%(refname)',
                                 'refs/heads/', 'refs/tags/', 'refs/remotes/origin/']).lines.map(&:strip).sort
      refs.each do |ref|
        stdout, _stderr, status = @runner.archive_cleanup_capture(
          ['git', "--git-dir=#{common}", 'rev-parse', '--verify', "#{ref}^{commit}"], allow_failure: true
        )
        next unless status.success? && stdout.strip.match?(SHA)
        return [ref, stdout.strip] if ancestor?(common, head, stdout.strip)
      end
      nil
    end

    def reprove!(proof, mode)
      common = @runner.archive_cleanup_repository(proof.fetch('project'))
      if mode == 'archived'
        unless common == proof.fetch('common_dir') && directory_identity(common) == proof.fetch('common_identity') &&
               resolve_commit(common, proof.fetch('ref')) == proof.fetch('head')
          raise Error, "archive local recovery ref changed: #{proof.fetch('name')}"
        end
        return
      end
      unless common == proof.fetch('common_dir') && directory_identity(common) == proof.fetch('common_identity') &&
             git(['git', "--git-dir=#{common}", 'config', '--get', 'remote.origin.url']).strip == proof.fetch('origin')
        raise Error, "archive retained repository identity changed: #{proof.fetch('name')}"
      end
      shared_master = proof.fetch('kind') == 'registered' &&
                      @runner.archive_cleanup_shared_master_retained?(proof, common, proof.fetch('head'), mode:)
      if !shared_master && proof.fetch('branch') && resolve_commit(common, "refs/heads/#{proof.fetch('branch')}") != proof.fetch('head')
        detail = mode == 'complete' ? 'feature branch changed after merge proof' : 'feature branch changed during archival'
        raise Error, "#{detail}: #{proof.fetch('name')}"
      end
      if mode == 'complete'
        current_default = proof.fetch('default_branch')
        if !shared_master && %w[registered additional].include?(proof.fetch('kind'))
          repository = proof.slice('branch', 'default_branch', 'initial_base_sha')
          actual = @runner.archive_cleanup_branch_proof(repository, common, proof.fetch('branch'), current_default,
                        allow_unpushed: proof.fetch('allow_unpushed'))
          unless actual.fetch(:local_head) == proof.fetch('head') &&
                 (!actual.fetch(:feature_remote) || actual.fetch(:remote_head) == proof.fetch('head'))
            raise Error, "feature head changed during archive cleanup: #{proof.fetch('name')}"
          end
        elsif !shared_master
          fetch_refs!(common, [current_default])
        end
      end
      tip = resolve_commit(common, proof.fetch('ref'))
      unless ancestor?(common, proof.fetch('head'), tip)
        raise Error, "archive retention ref no longer reaches sealed HEAD: #{proof.fetch('name')}"
      end
    end

    def prove_absent!(record, registrations:)
      path = absolute(record.fetch('path'))
      if exists?(path) || registrations.key?(path)
        raise Error, "archive worktree path or registration remains after removal: #{path}"
      end
      return unless exists?(record.fetch('admin_dir'))

      # Git reuses administration basenames after worktree removal. A different
      # registered checkout can own this name now; never remove or edit it.
      admin = record.fetch('admin_dir')
      identity = directory_identity(admin)
      pointer = File.binread(File.join(admin, 'gitdir'), 4097).strip
      checkout = File.dirname(pointer)
      # After confirmed removal the filesystem may recycle the admin inode
      # too. Require a distinct checkout in that case, and always prove the
      # replacement registration in both directions.
      replaced = identity != record.fetch('admin_identity') ||
                 (record.fetch('removed') && directory_identity(checkout) != record.fetch('identity'))
      unless replaced && pointer == File.expand_path(pointer) &&
             File.basename(pointer) == '.git' && !below_group?(checkout) && checkout != @group &&
             File.file?(pointer) && !File.symlink?(pointer) &&
             File.binread(pointer, 4097).strip == "gitdir: #{admin}" &&
             directory_identity(record.fetch('common_dir')) == record.fetch('common_identity') &&
             registrations.fetch(checkout, []).map { |row| validate_registration(checkout, row, allow_locked: true) }
                          .any? { |entry| entry.fetch('common_dir') == record.fetch('common_dir') } &&
             git(['git', '-C', checkout, 'rev-parse', '--absolute-git-dir']).strip == admin &&
             File.realpath(File.expand_path(git(['git', '-C', checkout, 'rev-parse', '--git-common-dir']).strip, checkout)) == record.fetch('common_dir') &&
             directory_identity(admin) == identity
        raise Error, "archive worktree administration remains or its replacement is unverified: #{admin}"
      end
    rescue Errno::ENOENT, Errno::ENOTDIR => e
      raise Error, "archive worktree administration replacement is unavailable: #{e.message}"
    end

    def inventory_digest(inventory)
      immutable = inventory.merge(
        'worktrees' => inventory.fetch('worktrees').map { |record| record.reject { |key, _value| key == 'removed' } },
        'containers' => inventory.fetch('containers').map { |record| record.reject { |key, _value| key == 'removed' } }
      )
      Digest::SHA256.hexdigest(JSON.generate(canonical(immutable)))
    end

    def canonical(value)
      case value
      when Hash then value.keys.sort.to_h { |key| [key, canonical(value.fetch(key))] }
      when Array then value.map { |item| canonical(item) }
      else value
      end
    end

    def keys?(value, keys)
      value.is_a?(Hash) && value.keys.sort == keys.sort
    end

    def valid_relative?(value, empty: false)
      value.is_a?(String) && (empty && value.empty? ||
        !value.empty? && !value.start_with?('/') && !value.match?(/[[:cntrl:]]/) &&
        value.split('/').none? { |part| ['', '.', '..'].include?(part) })
    end

    def identity?(value)
      keys?(value, %w[dev ino]) && value.values.all? { |part| part.is_a?(Integer) && part >= 0 }
    end

    def boolean?(value)
      value == true || value == false
    end

    def validate!(sidecar)
      inventory = sidecar['inventory'] if sidecar.is_a?(Hash)
      pi = sidecar.is_a?(Hash) && sidecar.key?('pi')
      targets = sidecar.is_a?(Hash) && sidecar.key?('codex_targets')
      snajpagent = sidecar.is_a?(Hash) && sidecar.key?('snajpagent')
      valid = (!targets || !pi && sidecar['retained_thread_id'] && WorkspaceCodexTargets.valid?(sidecar['codex_targets'])) &&
        keys?(sidecar, KEYS + (pi ? ['pi'] : []) + (targets ? ['codex_targets'] : []) + (snajpagent ? ['snajpagent'] : [])) && [1, 2, 3, 4, 5].include?(sidecar['schema']) && (sidecar['schema'] == 4) == sidecar.key?('pi') && (sidecar['schema'] == 5) == snajpagent && sidecar['sealed'] == true &&
        sidecar['workspace'] == @workspace && sidecar['slug'] == @slug &&
        sidecar['operation_id'].is_a?(String) && sidecar['operation_id'].match?(DIGEST) &&
        ([3, 4, 5].include?(sidecar['schema']) ? %w[complete abandoned archived].include?(sidecar['mode']) : (sidecar['schema'] == 2 ? sidecar['mode'] == 'archived' : %w[complete abandoned].include?(sidecar['mode']))) &&
        timestamp?(sidecar['finalized_at']) &&
        sidecar['target_tracking_sha256'].is_a?(String) && sidecar['target_tracking_sha256'].match?(DIGEST) &&
        (sidecar['retained_thread_id'].nil? || sidecar['retained_thread_id'].is_a?(String) && sidecar['retained_thread_id'].match?(/\A[0-9A-Za-z-]+\z/)) &&
        boolean?(sidecar['completed']) && keys?(inventory, INVENTORY_KEYS) &&
        identity?(inventory['tracking_identity']) && inventory['source_sha256'].is_a?(String) && inventory['source_sha256'].match?(DIGEST) &&
        inventory['registered_heads'].is_a?(Hash) && inventory['registered_heads'].all? { |name, head| valid_part?(name) && head.is_a?(String) && head.match?(SHA) } &&
        inventory['worktrees'].is_a?(Array) && inventory['containers'].is_a?(Array) && inventory['proofs'].is_a?(Array)
      @runner.archive_cleanup_validate_pi!(sidecar.fetch('pi'), @slug) if valid && sidecar.key?('pi')
      @runner.archive_cleanup_validate_snajpagent!(sidecar.fetch('snajpagent'), sidecar.fetch('operation_id')) if valid && snajpagent
      if valid
        repositories = Hash.new { |dirs, project| dirs[project] = @runner.archive_cleanup_repository(project) }
        valid &&= inventory['worktrees'].all? do |record|
          keys?(record, WORKTREE_KEYS) && valid_relative?(record['path']) && valid_part?(record['project']) &&
            record['common_dir'] == repositories[record['project']] &&
            record['admin_dir'].is_a?(String) && File.dirname(record['admin_dir']) == File.join(record['common_dir'], 'worktrees') &&
            %w[identity admin_identity common_identity].all? { |key| identity?(record[key]) } &&
            record['head'].is_a?(String) && record['head'].match?(SHA) &&
            (record['branch'].nil? || valid_branch?(record['branch'])) &&
            (sidecar['mode'] == 'archived' ? boolean?(record['dirty']) : record['dirty'] == false) && boolean?(record['removed'])
        end
        valid &&= inventory['containers'].all? { |record| keys?(record, %w[path identity removed]) && valid_relative?(record['path'], empty: true) && identity?(record['identity']) && boolean?(record['removed']) }
        valid &&= inventory['proofs'].all? do |proof|
          keys?(proof, PROOF_KEYS) && %w[registered additional default detached].include?(proof['kind']) &&
            valid_relative?(proof['name']) && valid_part?(proof['project']) &&
            proof['common_dir'] == repositories[proof['project']] && identity?(proof['common_identity']) &&
            proof['origin'].is_a?(String) && (sidecar['mode'] == 'archived' || !proof['origin'].empty?) && !proof['origin'].include?("\0") &&
            (proof['branch'].nil? || valid_branch?(proof['branch'])) &&
            (proof['default_branch'].nil? || valid_branch?(proof['default_branch'])) &&
            %w[head tip].all? { |key| proof[key].is_a?(String) && proof[key].match?(SHA) } &&
            valid_retained_ref?(proof['ref']) &&
            (proof['initial_base_sha'].nil? || proof['initial_base_sha'].is_a?(String) && proof['initial_base_sha'].match?(SHA)) &&
            boolean?(proof['allow_unpushed'])
        end
        # Cross-record checks can index rows only after every row's shape has
        # been proved. Malformed persisted input must remain a normal refusal.
        raise Error, "invalid archive cleanup sidecar: #{path}" unless valid

        valid &&= %w[worktrees containers].all? { |kind| inventory[kind].map { |record| record['path'] }.uniq.length == inventory[kind].length }
        proofs = inventory['proofs'].to_h { |proof| [proof['name'], proof] }
        registered = inventory['proofs'].select { |proof| proof['kind'] == 'registered' }
        valid &&= proofs.length == inventory['proofs'].length &&
          registered.to_h { |proof| [proof['name'], proof['head']] } == inventory['registered_heads']
        valid &&= inventory['worktrees'].all? do |record|
          proof = proofs[record['path']]
          proof && %w[common_dir head branch].all? { |key| proof[key] == record[key] }
        end
        valid &&= inventory['proofs'].all? do |proof|
          if proof['kind'] == 'detached'
            proof['branch'].nil? && !proof['allow_unpushed']
          else
            (sidecar['mode'] == 'archived' || !proof['branch'].nil?) && (proof['kind'] == 'registered' || !proof['allow_unpushed'])
          end && (sidecar['mode'] != 'complete' || !proof['default_branch'].nil?)
        end
        valid &&= sidecar['inventory_sha256'] == inventory_digest(inventory)
        valid &&= !sidecar['completed'] || inventory.values_at('worktrees', 'containers').flatten.all? { |record| record['removed'] }
      end
      raise Error, "invalid archive cleanup sidecar: #{path}" unless valid
    rescue KeyError, TypeError, ArgumentError => e
      raise Error, "invalid archive cleanup sidecar: #{e.message}"
    end

    def valid_branch?(value)
      return false unless value.is_a?(String) && !value.empty?

      value != 'HEAD' && !value.start_with?('-') && valid_ref_syntax?("refs/heads/#{value}")
    end

    def valid_retained_ref?(value)
      value.is_a?(String) && value.match?(%r{\Arefs/(?:heads/|tags/|remotes/origin/|dev-session-archives/)}) &&
        valid_ref_syntax?(value)
    end

    # Only Git's syntax rule is constant across this cleanup. Ref targets,
    # repository ownership and retention are always checked against Git.
    def valid_ref_syntax?(ref)
      @valid_refs ||= {}
      return true if @valid_refs.key?(ref)

      _stdout, _stderr, status = @runner.archive_cleanup_capture(
        ['git', 'check-ref-format', ref], allow_failure: true
      )
      status.success? && (@valid_refs[ref] = true)
    end

    def write(sidecar, create: false)
      validate!(sidecar)
      encoded = JSON.generate(sidecar) + "\n"
      raise Error, "archive cleanup inventory exceeds 1 MiB: #{@slug}" if encoded.bytesize > MAX_BYTES
      raise Error, "archive cleanup sidecar already exists: #{@slug}" if create && exists?(path)

      temporary = "#{path}.#{$$}.tmp"
      File.open(temporary, File::WRONLY | File::CREAT | File::EXCL, 0o600) do |file|
        file.write(encoded)
        file.flush
        file.fsync
      end
      publish = lambda do
        File.rename(temporary, path)
        fsync_directory(File.dirname(path))
      end
      if create
        @runner.archive_cleanup_publish_binding(sidecar, &publish)
      else
        publish.call
      end
    ensure
      File.unlink(temporary) if temporary && exists?(temporary)
    end
  end
end
