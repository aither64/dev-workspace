# frozen_string_literal: true

# Frozen source-side predicate from e06f9fee3d02eb7ebdfdc8c441e7457ee1951c13.
# The transition harness supplies the other unchanged host methods.
module DevWorkspaceHost
  module LiveSwitchPolicyThree
    RUNTIME_CONTRACT = {'livePackageSwitchPolicy' => 3}.freeze

    private

    def live_package_switch_contract?(package)
      return false unless package.is_a?(String)

      path = File.join(package, 'share/workspace-portal/runtime-contract.json')
      payload = File.binread(path, 64 * 1024 + 1)
      return false if payload.bytesize > 64 * 1024

      contract = parse_strict_json_object(payload, 'live package switch contract', 64 * 1024)
      contract['livePackageSwitchPolicy'] == RUNTIME_CONTRACT.fetch('livePackageSwitchPolicy')
    rescue Error, SystemCallError
      false
    end
  end
end
