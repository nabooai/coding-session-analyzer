# typed: false
# frozen_string_literal: true

# Homebrew formula for csa-client. This repo is the tap:
#   brew tap csa/csa https://github.com/nabooai/coding-session-analyzer
#   brew install csa-client
#
# After each client release, set `version` to the tag without its `v` and each sha256 to the
# matching line of that release's checksums.txt (the release job summary prints both). The two
# fields are marked RELEASE-AUTOMATION.
class CsaClient < Formula
  desc "Watches Claude Code sessions and ships them to your team's CSA server"
  homepage "https://github.com/nabooai/coding-session-analyzer"
  version "0.1.2" # RELEASE-AUTOMATION: set to the git tag (no leading `v`)

  on_macos do
    on_arm do
      url "https://github.com/nabooai/coding-session-analyzer/releases/download/v#{version}/csa-client-darwin-arm64"
      sha256 "4c0a405b8258443cad6907b098176d2b6421dc0e15c9fa02abe7c19e0b4b0f90" # RELEASE-AUTOMATION
    end
    on_intel do
      url "https://github.com/nabooai/coding-session-analyzer/releases/download/v#{version}/csa-client-darwin-amd64"
      sha256 "dd61b9e8f1a14c7ddb8963d457d61f5ffd45d2837c9a5ec23e8ff87e1c01660b" # RELEASE-AUTOMATION
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/nabooai/coding-session-analyzer/releases/download/v#{version}/csa-client-linux-arm64"
      sha256 "7852695441bbb10ab1c8cc85561f9b6efee0f5acbf9379729901d1d09392c60c" # RELEASE-AUTOMATION
    end
    on_intel do
      url "https://github.com/nabooai/coding-session-analyzer/releases/download/v#{version}/csa-client-linux-amd64"
      sha256 "fc0b71c33de978c4bb41c299aa21d726b4b9aa6fd3e0fa30f304bab6bbbfb6e0" # RELEASE-AUTOMATION
    end
  end

  def install
    # The download lands under its asset name (csa-client-<os>-<arch>); install it as `csa-client`.
    bin.install Dir["csa-client-*"].first => "csa-client"
  end

  test do
    # Release automation stamps the same tag into the binary (-ldflags "-X main.version=<tag>"),
    # so the reported version contains the formula version.
    assert_match version.to_s, shell_output("#{bin}/csa-client version")
  end
end
