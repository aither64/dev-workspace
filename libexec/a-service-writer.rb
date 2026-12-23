# frozen_string_literal: true

require 'json'

module AServiceWriter
  selection = JSON.parse(File.read(File.join(__dir__, 'selection.json')))
  RUNTIME = selection.fetch('runtime')
  NAME = selection.fetch('workspaceName')
  ROOT = selection.fetch('workspaceRoot')

  def self.command?(argv)
    argv.first == 'service' || argv.first(2) == %w[auto-archive scan]
  end
end
