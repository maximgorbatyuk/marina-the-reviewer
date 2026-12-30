#!/usr/bin/env python3
"""Build the version on GitHub main and optionally publish it from macOS."""

import argparse
import hashlib
import json
import os
import pathlib
import platform
import shutil
import subprocess
import sys
import tarfile
import tempfile

import update_homebrew as homebrew
from release import existing_release, release_asset_names, release_complete, release_state


GORELEASER_VERSION = "2.19.0"
GITHUB = "https://github.com"
PACKAGE = "maximgorbatyuk/tap/marina-the-reviewer"
GIT = ["git", "-c", "credential.helper=", "-c", f"credential.{GITHUB}.helper=!gh auth git-credential"]


def run(*command, cwd=None, capture=False, env=None):
    result = subprocess.run(command, cwd=cwd, env=env, check=True, text=True, stdout=subprocess.PIPE if capture else None)
    return result.stdout.strip() if capture else None


def git_identity(account):
    login = account["login"]
    email = f"{account['id']}+{login}@users.noreply.github.com"
    return ["-c", f"user.name={login}", "-c", f"user.email={email}"]


def extract_binary(archive, member, destination):
    with tarfile.open(archive, "r:gz") as bundle:
        entry = bundle.getmember(member)
        if not entry.isfile():
            raise ValueError(f"Expected a regular file in {archive.name}: {member}")
        with bundle.extractfile(entry) as source, destination.open("wb") as binary:
            shutil.copyfileobj(source, binary)
    destination.chmod(0o755)


def download_tool(directory, repository, tag, archive, member):
    release = homebrew.api(f"repos/{repository}/releases/tags/{tag}")
    digest = next((asset.get("digest") for asset in release["assets"] if asset["name"] == archive), None)
    if not digest or not digest.startswith("sha256:"):
        raise ValueError(f"No SHA-256 digest for {repository} {tag} asset {archive}")
    homebrew.gh("release", "download", tag, "--repo", repository, "--pattern", archive, "--dir", str(directory))
    downloaded = directory / archive
    if "sha256:" + hashlib.sha256(downloaded.read_bytes()).hexdigest() != digest:
        raise ValueError(f"Downloaded tool does not match its GitHub checksum: {archive}")
    binary = directory / pathlib.Path(member).name
    extract_binary(downloaded, member, binary)
    return binary


def verified_assets(dist, version):
    assets = [dist / name for name in release_asset_names(version)]
    for asset in assets:
        if not asset.is_file() or asset.stat().st_size == 0:
            raise ValueError(f"Missing or empty release asset: {asset.name}")
    checksums = (dist / "checksums.txt").read_text()
    for asset in assets[1:]:
        if hashlib.sha256(asset.read_bytes()).hexdigest() != homebrew.checksum_for(checksums, asset.name):
            raise ValueError(f"Release checksum mismatch: {asset.name}")
    return assets


def verify_binary(binary, version, commit):
    identity = json.loads(run(str(binary), "--version", "--json", capture=True))
    if identity.get("version") != version or identity.get("commit") != commit:
        raise ValueError(f"Expected binary version {version} at {commit}: {binary}")


def build_release(repo, state):
    machine = platform.machine()
    arch = {"arm64": "arm64", "x86_64": "amd64"}.get(machine)
    if arch is None:
        raise ValueError(f"Unsupported Mac architecture: {machine}")
    linter_tag = (repo / ".golangci-lint-version").read_text().strip()
    linter_directory = f"golangci-lint-{linter_tag.removeprefix('v')}-darwin-{arch}"
    version, commit, tag = state["version"], state["commit"], state["tag"]
    with tempfile.TemporaryDirectory(prefix="marina-release-tools-") as temporary:
        tools = pathlib.Path(temporary)
        goreleaser = download_tool(tools, "goreleaser/goreleaser", f"v{GORELEASER_VERSION}", f"goreleaser_Darwin_{machine}.tar.gz", "goreleaser")
        download_tool(tools, "golangci/golangci-lint", linter_tag, f"{linter_directory}.tar.gz", f"{linter_directory}/golangci-lint")
        # The lint gate tests replace the linter using PATH in their nested make calls.
        env = {**os.environ, "PATH": os.pathsep.join((str(tools), os.environ.get("PATH", os.defpath)))}
        env.pop("GOLANGCI_LINT", None)
        run("make", "verify", cwd=repo, env=env)
        run(str(goreleaser), "check", cwd=repo)
        run(str(goreleaser), "release", "--clean", "--skip=publish", cwd=repo, env={**os.environ, "GORELEASER_CURRENT_TAG": tag})
        dist = repo / "dist"
        assets = verified_assets(dist, version)
        binary = tools / "marinadoreview"
        extract_binary(dist / f"marina-the-reviewer_{version}_darwin_{arch}.tar.gz", "marinadoreview", binary)
        verify_binary(binary, version, commit)
        run(str(binary), "--help", capture=True)
        json.loads(run(str(binary), "capabilities", "--json", capture=True))
    return assets


def validate_formula(source, head, version, commit):
    env = {**os.environ, "HOMEBREW_NO_AUTO_UPDATE": "1", "HOMEBREW_NO_INSTALL_CLEANUP": "1", "HOMEBREW_NO_INSTALLED_DEPENDENTS_CHECK": "1"}
    tap = PACKAGE.rsplit("/", 1)[0]
    run("brew", "tap", tap, env=env)
    checkout = pathlib.Path(run("brew", "--repository", tap, capture=True, env=env))
    if run("git", "status", "--porcelain", cwd=checkout, capture=True):
        raise ValueError(f"The Homebrew tap checkout has local changes: {checkout}")
    branch = run("git", "branch", "--show-current", cwd=checkout, capture=True)
    original = run("git", "rev-parse", "HEAD", cwd=checkout, capture=True)
    run("git", "fetch", "--no-tags", str(source), head, cwd=checkout)
    run("git", "switch", "--detach", head, cwd=checkout)
    try:
        trust = subprocess.run(["brew", "command", "trust"], env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        if trust.returncode == 0:
            run("brew", "trust", "--formula", PACKAGE, env=env)
        installed = run("brew", "list", "--formula", "--full-name", capture=True, env=env).splitlines()
        action = "reinstall" if PACKAGE in installed else "install"
        run("brew", action, "--build-from-source", PACKAGE, env=env)
        run("brew", "test", PACKAGE, env=env)
        run("brew", "style", PACKAGE, env=env)
        run("brew", "audit", "--strict", "--online", PACKAGE, env=env)
        prefix = pathlib.Path(run("brew", "--prefix", PACKAGE, capture=True, env=env))
        verify_binary(prefix / "bin" / "marinadoreview", version, commit)
        if run("git", "rev-parse", "HEAD", cwd=checkout, capture=True) != head:
            raise ValueError("The Homebrew tap checkout changed during validation")
    finally:
        restore = [branch] if branch else ["--detach", original]
        run("git", "switch", *restore, cwd=checkout)


def publish_tap(tag, commit, account):
    version = homebrew.release_version(tag)
    formula = homebrew.release_formula(tag, commit)
    url = f"{GITHUB}/{homebrew.TAP}.git"
    ref = f"repos/{homebrew.TAP}/git/ref/heads/main"
    base = homebrew.api(ref)["object"]["sha"]
    current, _ = homebrew.formula_at(base)
    reason = homebrew.skip_reason(current, version, formula)
    if reason == "unchanged":
        print(f"The Homebrew tap already contains {tag}", flush=True)
        return
    if reason == "newer_version":
        raise ValueError("The Homebrew tap already has a newer version")

    with tempfile.TemporaryDirectory(prefix="marina-release-tap-") as temporary:
        checkout = pathlib.Path(temporary) / "tap"
        run(*GIT, "clone", "--no-checkout", "--single-branch", "--branch", "main", url, str(checkout))
        run("git", "switch", "--detach", base, cwd=checkout)
        path = checkout / homebrew.FORMULA
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(formula)
        run("git", "add", "--", homebrew.FORMULA, cwd=checkout)
        run("git", *git_identity(account), "commit", "-m", f"chore: update marinadoreview to {version}", "--", homebrew.FORMULA, cwd=checkout)
        head = run("git", "rev-parse", "HEAD", cwd=checkout, capture=True)
        validate_formula(checkout, head, version, commit)
        if homebrew.release_formula(tag, commit) != formula:
            raise ValueError("Release assets changed during Homebrew validation")
        if homebrew.api(ref)["object"]["sha"] != base:
            raise ValueError("Homebrew tap main changed during validation; rerun the publisher")
        run(*GIT, "push", "origin", f"{head}:refs/heads/main", cwd=checkout)
    if homebrew.api(ref)["object"]["sha"] != head:
        raise ValueError("Cannot verify the published Homebrew formula commit")
    print(f"Published Homebrew formula at {head}", flush=True)


def release_from_main(repo, account, publish):
    state = release_state(repo)
    version, commit, tag = state["version"], state["commit"], state["tag"]
    repository_api = f"repos/{homebrew.REPOSITORY}"
    print(f"Selected {tag} at {commit}", flush=True)
    release = existing_release(tag)
    if release is None:
        if not state["exists"]:
            run("git", *git_identity(account), "tag", "-a", tag, "-m", f"Release {version}", cwd=repo)
        if run("git", "cat-file", "-t", f"refs/tags/{tag}", cwd=repo, capture=True) != "tag":
            raise ValueError(f"Existing {tag} is not an annotated tag")
        assets = build_release(repo, state)
        if not publish:
            print(f"Verified {len(assets)} release assets in a temporary checkout", flush=True)
            return
        if homebrew.api(f"{repository_api}/git/ref/heads/main")["object"]["sha"] != commit:
            raise ValueError("GitHub main changed during the build; rerun to select its current VERSION")
        run(*GIT, "push", "origin", f"refs/tags/{tag}", cwd=repo)
        release = existing_release(tag)
        if release is None:
            if homebrew.api(f"{repository_api}/commits/{tag}")["sha"] != commit:
                raise ValueError("Pushed tag does not point to the selected commit")
            try:
                homebrew.gh("release", "create", tag, "--repo", homebrew.REPOSITORY, "--verify-tag", "--title", tag,
                            "--notes-file", str(repo / "dist" / "CHANGELOG.md"), *(str(asset) for asset in assets))
            except RuntimeError:
                release = existing_release(tag)
                if not release_complete(release, version):
                    raise
            else:
                release = existing_release(tag)

    if not release_complete(release, version):
        raise ValueError(f"GitHub Release {tag} is incomplete; inspect its assets before retrying")
    if homebrew.api(f"{repository_api}/commits/{tag}")["sha"] != commit:
        raise ValueError("Release tag does not point to the selected commit")
    print(f"Verified GitHub Release {GITHUB}/{homebrew.REPOSITORY}/releases/tag/{tag}", flush=True)
    if publish:
        publish_tap(tag, commit, account)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--publish", action="store_true", help="Push the tag, upload the release, and validate and publish the Homebrew formula")
    args = parser.parse_args()
    if platform.system() != "Darwin":
        raise ValueError("Run this release script on macOS")
    required = ["gh", "git", "go", "make"]
    if args.publish:
        required.append("brew")
    for name in required:
        if not shutil.which(name):
            raise ValueError(f"Required command not found: {name}")
    for name in ("GH_TOKEN", "GITHUB_TOKEN", "GH_DEBUG"):
        os.environ.pop(name, None)
    os.environ.update(GH_HOST="github.com", GH_PROMPT_DISABLED="1", GIT_TERMINAL_PROMPT="0")
    account = homebrew.api("user")
    if args.publish:
        for repository in (homebrew.REPOSITORY, homebrew.TAP):
            if not homebrew.api(f"repos/{repository}").get("permissions", {}).get("push"):
                raise ValueError(f"The active gh account needs write access to {repository}")
    with tempfile.TemporaryDirectory(prefix="marina-release-") as temporary:
        repo = pathlib.Path(temporary) / "repo"
        run(*GIT, "clone", "--no-checkout", "--single-branch", "--branch", "main", f"{GITHUB}/{homebrew.REPOSITORY}.git", str(repo))
        run(*GIT, "fetch", "--tags", "origin", cwd=repo)
        run("git", "switch", "--detach", "origin/main", cwd=repo)
        release_from_main(repo, account, args.publish)


if __name__ == "__main__":
    try:
        main()
    except (ValueError, RuntimeError, OSError, subprocess.CalledProcessError, tarfile.TarError, KeyError) as error:
        sys.exit(f"Local release failed: {error}")
