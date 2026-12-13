# typed: false
# frozen_string_literal: true

# Homebrew formula for csa-client. This repo is the tap:
#   brew tap csa/csa https://github.com/nabooai/coding-session-analyzer
#   brew trust csa/csa
#   brew install csa-client
#
# Current Homebrew taps this repository, then refuses to load the formula until the tap is
# trusted. `brew trust csa/csa` records https://github.com/nabooai/coding-session-analyzer.
#
# After each client release, set `version` to the tag without its `v` and each sha256 to the
# matching line of that release's checksums.txt (the release job summary prints both). The two
# fields are marked RELEASE-AUTOMATION.
class CsaClient < Formula
  desc "Watches Claude Code sessions and ships them to your team's CSA server"
  homepage "https://github.com/nabooai/coding-session-analyzer"
  version "0.2.5" # RELEASE-AUTOMATION: set to the git tag (no leading `v`)

  on_macos do
    on_arm do
      url "https://github.com/nabooai/coding-session-analyzer/releases/download/v#{version}/csa-client-darwin-arm64"
      sha256 "6c2427057f5af1ae8dcf1c5b605d59c066cfca4f8b82cb38a181e25649d07a03" # RELEASE-AUTOMATION
    end
    on_intel do
      url "https://github.com/nabooai/coding-session-analyzer/releases/download/v#{version}/csa-client-darwin-amd64"
      sha256 "23cb77d45dc14f4d1009dfca815cf29c7d1f9d844113680a38ed42951259f5b7" # RELEASE-AUTOMATION
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/nabooai/coding-session-analyzer/releases/download/v#{version}/csa-client-linux-arm64"
      sha256 "e1e3987ddd1f290fc59fde49cc7132ba4de6f9c4318d17e36ff90f8985635755" # RELEASE-AUTOMATION
    end
    on_intel do
      url "https://github.com/nabooai/coding-session-analyzer/releases/download/v#{version}/csa-client-linux-amd64"
      sha256 "dc7e486fbc82556561e20ea5a929f75be6a479f020af0a0af2009734ce17a6ae" # RELEASE-AUTOMATION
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
