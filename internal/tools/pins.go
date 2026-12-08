package tools

// The agent CLIs and their hashes a runner uses until it has resolved and
// checked newer ones from the vendors (EMBER-57; CLR-317, Versions), and
// Node and ripgrep, which stay pinned. Bump them on purpose, all in this
// file: a new set gets a new volume.
const (
	ClaudeVersion = "2.1.316"
	// OpenCodeVersion is the version of the npm platform packages
	// opencode-linux-<arch>[-musl].
	OpenCodeVersion = "1.19.5"
	// CodexVersion is the GitHub release rust-v<CodexVersion> of openai/codex.
	CodexVersion = "0.167.0"
	// GeminiVersion is the npm package @google/gemini-cli, a self-contained JS
	// bundle that needs Node.
	GeminiVersion = "0.67.0"
	// RipgrepVersion is the GitHub release of BurntSushi/ripgrep that
	// OpenCode 1.19.5 downloads when it finds no rg (CLR-251).
	RipgrepVersion = "15.1.0"
	// NodeVersion is the nodejs.org release, for glibc images; musl takes node
	// from muslLibsImage, the same version.
	NodeVersion = "22.23.4"
	// AgyVersion is Antigravity CLI's release, AgyBuild the build number its
	// tarballs' path holds (agy.go).
	AgyVersion = "1.5.26"
	AgyBuild   = "5842117080252416"
	// PythonVersion is the CPython of astral-sh/python-build-standalone's
	// release PythonBuild that runs Mistral Vibe, a Python program, on glibc
	// images: Mistral ships no musl wheel of it (decision
	// 2026-12-07-vibe-tools-volume). Vibe itself follows its PyPI releases.
	PythonVersion = "3.14.10"
	PythonBuild   = "20261201"
	// pythonLib is PythonVersion's library folder, and pythonTag its wheel tag.
	pythonLib = "python3.14"
	pythonTag = "cp314"
)

// Pinned is the agent CLIs of this file, the fallback until the runner has
// made newer ones live. It has no Mistral Vibe: Vibe's wheels are some
// hundred hashes per arch, so it comes with the first release the runner
// resolves and checks (decision 2026-12-07-vibe-tools-volume).
func Pinned() Versions {
	return Versions{
		Claude: ClaudeVersion, ClaudeSHA256: claudeSHA256,
		OpenCode: OpenCodeVersion, OpenCodeSRI: openCodeSRI,
		Codex: CodexVersion, CodexSHA256: codexSHA256, CodexHostSHA256: codexHostSHA256,
		Gemini: GeminiVersion, GeminiSRI: geminiSRI,
		Agy: AgyVersion, AgyBuild: AgyBuild, AgySRI: agySRI,
	}
}

// agySRI is per platform the SHA-512 of Antigravity CLI's tarball, from
// Google's release manifests (manifests/<platform>.json, sha512) as an npm
// integrity; the downloaded tarballs matched.
var agySRI = map[string]string{
	"linux-x64":        "sha512-Mp5gdYJrEwR3FAzFPRnFHckjNtQXKDkC0zQUoL704/vJxQTJPYwxdO1eJEnZN47f/vuurKDAocQKSy+3T7f+gQ==",
	"linux-arm64":      "sha512-5MIaufLU4gH5h+rBOlephIdNWsW66o+K7XqXa9IY8aaRxstqxnqpMW8WU8Tag7wd8tRHSNALR0jP5QfuXwx/Sg==",
	"linux-x64-musl":   "sha512-WkQxpzDscvi9bgSbySHKNNMQ62x4XweWxkwI4hDNUpycb+3uk4ZlPi3Bgg6Bk0GYhHMRTMxLWX8hWZB9AENctg==",
	"linux-arm64-musl": "sha512-jk/tTOrMmAza6vuqlHgwc+Wmzm5+gt3idsA7NfXHx7hTsZuI2exzPCFsD1WWg3f7tb7LsQqPa7rR1cSOd+NzoQ==",
}

// claudeSHA256 is per platform, copied from
// downloads.claude.ai/claude-code-releases/<ClaudeVersion>/manifest.json.
var claudeSHA256 = map[string]string{
	"linux-x64":        "fd13c70000fec3f2116dfbcbb6121210b4a29328bf0e46210a59dd594a67d824",
	"linux-arm64":      "55cdb8e162d190432696ea54010e0fca2e18d06fa7a7127fd563b9ffd4f22624",
	"linux-x64-musl":   "8bc3d015479b8b87dfde3f69f9bdb96c658758a8eb31892fd8fbece8d8a08bcf",
	"linux-arm64-musl": "d774cb39055cff62af476af32702f1fc4f888a7e395a37434a95d6f5a98818a0",
}

// openCodeSRI is the npm integrity of each opencode-<platform> tarball, from
// registry.npmjs.org/opencode-<platform>/<OpenCodeVersion>.
var openCodeSRI = map[string]string{
	"linux-x64":        "sha512-i1qh7VooLGML9xX6ud93y0JA8j/1aPeDYRKjsmYXrJX1TjIWHgBBMkEbEJPZthpWbsJg//XfBgR6Kb7+NPaJiQ==",
	"linux-arm64":      "sha512-u2HFRI6v1nNMVKiV34An8XrGBxJeZ+RCg2tYu3SqlGODKqKsr5RoEbaX1tnsfGb+rETh9AJVX9kS8dSZXPufsA==",
	"linux-x64-musl":   "sha512-y6nUbH3ViajN37KaVVy0/KnWv/i48Bx5QPv9Ul9ONJya1ossV7CHVb+ZNFc61M5GqlVtjCvZV7T0eBMqhJG7mg==",
	"linux-arm64-musl": "sha512-YxvpVPJ/jeevV93DVRiuOVbhkoJAuwQUadPDHPaw65aZkAKZ6OE7XySwCS+Rjlhzt7fPryisvAOjUtZkwfMBuQ==",
}

// codexSHA256 is per arch, the SHA-256 of codex-<target>.tar.gz as the GitHub
// release API lists it (assets[].digest) for rust-v<CodexVersion>. Codex ships
// static musl builds only, which run on glibc and musl images alike.
var codexSHA256 = map[string]string{
	"amd64": "9d64836106d5b374e90ee4454c7ebcde7ca7106558bd7e41a34b9f26ebda251a",
	"arm64": "843489acb4d4b1079745c36b03c5963b887b83155af208fd53584e33ee8eb281",
}

// codexHostSHA256 is per arch, the SHA-256 of codex-code-mode-host-<target>.tar.gz
// from the same release; Codex runs code mode in this host, which it looks
// for next to its own binary.
var codexHostSHA256 = map[string]string{
	"amd64": "b5074d5dd64643b2c073927e494a588eff31c1f5a27f12c1e2c45f9a6cf07dd4",
	"arm64": "6e99948fa20ca816a01f222a56afa261b321e00cbed611d76bb92c765fd11ec6",
}

// geminiSRI is the npm integrity of @google/gemini-cli 0.67.0 from
// registry.npmjs.org/@google/gemini-cli/0.67.0, dist.integrity.
const geminiSRI = "sha512-lDJfCcYem6/6QZdwZFiGfOu1ZxJJ+j4wsr4HlmcYBfqUHTDXLKDv1MPUXYL2Ok1ygdfMve0F5KrW/ORNZRSHIg=="

// nodeSHA256 is per arch, from nodejs.org/dist/v22.23.4/SHASUMS256.txt.
var nodeSHA256 = map[string]string{
	"amd64": "b8492284c76a54baf58d61668dd0e41ee0fc98adabf9503d30f05d08f55b4406",
	"arm64": "f7a1e486dbc8b286847815b477d4fb5e9fb963ed4489c3e1588853d685f589f9",
}

// ripgrepSHA256 is per ripgrep target, the SHA-256 of
// ripgrep-<RipgrepVersion>-<target>.tar.gz as the GitHub release API lists
// it (assets[].digest). The x86_64 musl build is static and serves glibc and
// musl images; aarch64 has a glibc build only, so arm64 musl images get no rg.
var ripgrepSHA256 = map[string]string{
	"x86_64-unknown-linux-musl": "1c9297be4a084eea7ecaedf93eb03d058d6faae29bbc57ecdaf5063921491599",
	"aarch64-unknown-linux-gnu": "2b661c6ef508e902f388e9098d9c4c5aca72c87b55922d94abdba830b4dc885e",
}

// pythonSHA256 is per arch, the SHA-256 of
// cpython-<PythonVersion>+<PythonBuild>-<target>-install_only_stripped.tar.gz
// as the GitHub release API lists it (assets[].digest).
var pythonSHA256 = map[string]string{
	"amd64": "5fb0ad8fb10728de5e0edc7d70b816263cbeed6760cea9d0bcd9846fd2039589",
	"arm64": "c621a9b25eeca6cd6f5d0d7c5b555c3a5d6035703986b0e14625cc181e83a34c",
}

// muslLibsImage supplies libstdc++ and libgcc_s, which OpenCode's musl build
// needs and a bare Alpine image lacks, and node for Gemini CLI on musl.
// Pinned by digest, so Docker checks it by hash (node 22.23.4 on Alpine
// 3.24.4, multi-arch index).
const muslLibsImage = "node:22-alpine@sha256:0e1754758c2df4cfa3e68d59e2e1b7374bb7fd9ea6328eaaacf15cc934af8202"
