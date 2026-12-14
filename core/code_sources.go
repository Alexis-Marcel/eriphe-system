package main

// codeSources are hosts no one is told what was asked of: registries and
// mirrors, not storage anyone may open and watch. An entry with a path is
// good for what starts with it.
var codeSources = []string{
	// GitHub's files.
	"codeload.github.com", "raw.githubusercontent.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com",
	"media.githubusercontent.com", "github-cloud.githubusercontent.com", "github-cloud.s3.amazonaws.com", "lfs.github.com",
	// JavaScript, Python, Go, Rust, Ruby, PHP, .NET.
	"registry.npmjs.org", "registry.yarnpkg.com", "nodejs.org", "pypi.org", "files.pythonhosted.org",
	"proxy.golang.org", "sum.golang.org", "storage.googleapis.com/proxy-golang-org-prod/", "go.dev", "dl.google.com",
	"index.crates.io", "static.crates.io", "crates.io", "static.rust-lang.org",
	"rubygems.org", "index.rubygems.org", "repo.packagist.org", "api.nuget.org",
	// Systems.
	"deb.debian.org", "security.debian.org", "archive.ubuntu.com", "security.ubuntu.com", "ports.ubuntu.com", "dl-cdn.alpinelinux.org",
	// Programs.
	"downloads.godotengine.org", "cdn.playwright.dev",
}

// tunnelSources are reached as they are, unread: Java keeps its authorities
// apart and would refuse the relay's. Nothing is published at these hosts.
var tunnelSources = []string{"repo.maven.apache.org", "repo1.maven.org", "plugins.gradle.org", "services.gradle.org", "downloads.gradle.org"}
