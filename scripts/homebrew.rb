#!/usr/bin/env ruby

require "digest"

abort "Usage: ruby scripts/homebrew.rb vX.Y.Z owner/project dist" unless ARGV.length == 3

tag, repository, directory = ARGV
abort "Tag must be a stable vX.Y.Z version" unless tag.match?(/\Av(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\z/)
unless repository.match?(%r{\A[A-Za-z0-9]+(?:-[A-Za-z0-9]+)*/[A-Za-z0-9_.-]+\z}) &&
       !%w[. ..].include?(repository.split("/").last)
  abort "Repository must be a GitHub owner/project name"
end

begin
  checksums = %w[darwin linux].to_h do |os|
    [os, %w[arm64 amd64].to_h do |arch|
      archive = File.join(directory, "nuka-chau-#{os}-#{arch}.tar.gz")
      [arch, Digest::SHA256.file(archive).hexdigest]
    end]
  end
rescue SystemCallError => e
  abort e.message
end

version = tag.delete_prefix("v")
release = "https://github.com/#{repository}/releases/download/#{tag}"

puts <<~RUBY
  class NukaChau < Formula
    desc "Explore code dependencies and change impact"
    homepage #{"https://github.com/#{repository}".dump}
    version #{version.dump}

    on_macos do
      on_arm do
        url #{"#{release}/nuka-chau-darwin-arm64.tar.gz".dump}
        sha256 #{checksums.fetch("darwin").fetch("arm64").dump}
      end
      on_intel do
        url #{"#{release}/nuka-chau-darwin-amd64.tar.gz".dump}
        sha256 #{checksums.fetch("darwin").fetch("amd64").dump}
      end
    end

    on_linux do
      on_arm do
        url #{"#{release}/nuka-chau-linux-arm64.tar.gz".dump}
        sha256 #{checksums.fetch("linux").fetch("arm64").dump}
      end
      on_intel do
        url #{"#{release}/nuka-chau-linux-amd64.tar.gz".dump}
        sha256 #{checksums.fetch("linux").fetch("amd64").dump}
      end
    end

    depends_on "node"

    def install
      libexec.install "nuka-chau", "adapters", "licenses"
      bin.install_symlink libexec/"nuka-chau"
    end

    test do
      require "json"
      require "shellwords"

      root = testpath/"project"
      root.mkpath
      (root/"Price.php").write <<~PHP
        <?php namespace App;
        class Price { public static function total() { return 12; } }
      PHP
      (root/"Cart.php").write <<~PHP
        <?php namespace App;
        class Cart { public function get() { return Price::total(); } }
      PHP

      options = ["-adapter", "php", "-root", root.to_s, "-json", "-cache-dir", (testpath/"cache").to_s]
      cli = (bin/"nuka-chau").to_s
      report = JSON.parse(shell_output([cli, *options, "-from", "Price.php#Price.total"].shelljoin))
      levels = report.fetch("files").to_h { |file| [file.fetch("path"), file.fetch("level")] }
      assert_equal({ "Price.php" => 0, "Cart.php" => 1 }, levels)

      stats = JSON.parse(shell_output([cli, "index", *options].shelljoin))
      assert_equal 2, stats.fetch("reused")
    end
  end
RUBY
