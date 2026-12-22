# frozen_string_literal: true

require 'optparse'

module WorkspaceStartOptions
  # The host routes an intent without handling help or shell completion.
  class IntentParser < OptionParser
    def add_officious; end
  end

  module_function

  def add_creation_receipt_options(parser, opts, error_class)
    parser.on('--automatic-goals BOOLEAN') do |value|
      raise error_class, 'automatic goal preference must be true or false' unless %w[true false].include?(value)
      opts[:automatic_goals] = value == 'true'
    end
    parser.on('--creation-receipt-id ID') { |value| opts[:creation_receipt_id] = value }
    parser.on('--creation-evidence FILE') { |value| opts[:creation_evidence] = value }
    parser.on('--expected-source SLUG') { |value| opts[:expected_source] = value }
    parser.on('--expected-source-thread ID') { |value| opts[:expected_source_thread] = value }
    parser.on('--expected-source-identity ID') { |value| opts[:expected_source_identity] = value }
  end

  def configure(parser, opts, error_class)
    add_creation_receipt_options(parser, opts, error_class)
    parser.on('--backend KIND') { |value| opts[:backend] = value }
    parser.on('--creation-phase PHASE') { |value| opts[:creation_phase] = value }
    parser.on('--creation-attempt ATTEMPT', Integer) { |value| opts[:creation_attempt] = value }
    parser.on('--session-incarnation ID') { |value| opts[:session_incarnation] = value }
    parser.on('--binding-revision REVISION', Integer) { |value| opts[:binding_revision] = value }
    parser.on('--execution-generation ID') { |value| opts[:execution_generation] = value }
    parser.on('--daybreak') { opts[:daybreak] = true }
    parser.on('--sensitive') { opts[:sensitive] = true }
    parser.on('--as-is') { opts[:as_is] = true }
    parser.on('--new') { opts[:new] = true }
    parser.on('--attach') { opts[:attach] = true }
    parser.on('--no-attach') { opts[:attach] = false }
    parser.on('--no-codex') { opts[:run_codex] = false }
    parser.on('--goal-file FILE') { |value| opts[:goal_file] = value }
    parser.on('--json') { opts[:json] = true }
    parser.on('--exclusive') { opts[:exclusive] = true }
    parser.on('--model MODEL') { |value| opts[:model] = value }
    parser.on('--effort EFFORT') { |value| opts[:effort] = value }
    parser.on('--provider PROVIDER') { |value| opts[:provider] = value }
    parser.on('--require-inherited-provider PROVIDER') { |value| opts[:required_provider] = value }
    parser.on('--team TEAM') { |value| opts[:team] = value }
    parser.on('--team-binding TOKEN') { |value| opts[:team_binding] = value }
    # Browser creation passes its accepted immutable snapshot through this
    # private transport. Normal terminal callers use --team, which resolves
    # the installed catalog once before any creation effect.
    parser.on('--team-preset FILE') { |value| opts[:team_preset] = value }
    parser
  end
end
