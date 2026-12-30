import hashlib
import pathlib
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import release_local


VERSION = "1.2.3"
TAG = "v" + VERSION
ACCOUNT = {"login": "release-user", "id": 123}
ARCHIVES = [
    f"marina-the-reviewer_{VERSION}_{target}.tar.gz"
    for target in ("darwin_arm64", "darwin_amd64", "linux_arm64", "linux_amd64", "source")
]


class LocalReleaseTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = pathlib.Path(directory.name)
        self.repo = self.root / "repo"
        self.remote = self.root / "remote.git"
        self.repo.mkdir()
        self.git("init", "--bare", str(self.remote))
        self.git("init", "--initial-branch=main")
        self.git("remote", "add", "origin", str(self.remote))
        (self.repo / "VERSION").write_text(VERSION + "\n")
        self.git("add", "VERSION")
        self.git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "Release version")
        self.git("push", "origin", "main")
        self.commit = self.git("rev-parse", "HEAD")
        self.dist = self.repo / "dist"
        self.assets = [self.dist / name for name in ["checksums.txt", *ARCHIVES]]
        self.release = {
            "tag_name": TAG, "draft": False, "prerelease": False,
            "assets": [{"name": path.name, "size": 1} for path in self.assets],
        }
        self.local = release_local

    def git(self, *args):
        return subprocess.run(["git", *args], cwd=self.repo, check=True, text=True, capture_output=True).stdout.strip()

    def remote_tags(self):
        return self.git("ls-remote", "--tags", "origin")

    def api(self, path):
        if path.endswith("/git/ref/heads/main"):
            return {"object": {"sha": self.commit}}
        if path.endswith("/commits/" + TAG):
            return {"sha": self.commit}
        self.fail(f"Unexpected GitHub API request: {path}")

    def test_builds_then_pushes_annotated_tag_and_uploads_expected_assets(self):
        def build(repo, state):
            self.assertEqual(repo, self.repo)
            self.assertEqual(state["version"], VERSION)
            self.assertEqual(self.remote_tags(), "")
            return self.assets

        def upload(*args):
            self.assertEqual(args[:3], ("release", "create", TAG))
            self.assertIn("--verify-tag", args)
            self.assertEqual(args[-len(self.assets):], tuple(map(str, self.assets)))
            self.assertIn(f"{self.commit}\trefs/tags/{TAG}^{{}}", self.remote_tags())

        with patch.object(self.local, "existing_release", side_effect=[None, None, self.release]), \
             patch.object(self.local, "build_release", side_effect=build), \
             patch.object(self.local.homebrew, "gh", side_effect=upload), \
             patch.object(self.local.homebrew, "api", side_effect=self.api), \
             patch.object(self.local, "publish_tap") as tap:
            self.local.release_from_main(self.repo, ACCOUNT, publish=True)
        tap.assert_called_once_with(TAG, self.commit)

    def test_dry_run_builds_without_pushing_tag_or_publishing(self):
        with patch.object(self.local, "existing_release", return_value=None), \
             patch.object(self.local, "build_release", return_value=self.assets) as build, \
             patch.object(self.local.homebrew, "gh") as gh, patch.object(self.local, "publish_tap") as tap:
            self.local.release_from_main(self.repo, ACCOUNT, publish=False)
        build.assert_called_once()
        self.assertEqual(self.remote_tags(), "")
        gh.assert_not_called()
        tap.assert_not_called()

    def test_complete_release_resumes_at_homebrew(self):
        self.git("tag", TAG)
        self.git("push", "origin", TAG)
        with patch.object(self.local, "existing_release", return_value=self.release), \
             patch.object(self.local.homebrew, "api", side_effect=self.api), \
             patch.object(self.local, "build_release") as build, patch.object(self.local, "publish_tap") as tap:
            self.local.release_from_main(self.repo, ACCOUNT, publish=True)
        build.assert_not_called()
        tap.assert_called_once_with(TAG, self.commit)

    def test_failed_build_never_pushes_a_tag(self):
        with patch.object(self.local, "existing_release", return_value=None), \
             patch.object(self.local, "build_release", side_effect=ValueError("broken build")):
            with self.assertRaisesRegex(ValueError, "broken build"):
                self.local.release_from_main(self.repo, ACCOUNT, publish=True)
        self.assertEqual(self.remote_tags(), "")

    def test_main_moving_during_build_requires_a_new_run(self):
        with patch.object(self.local, "existing_release", return_value=None), \
             patch.object(self.local, "build_release", return_value=self.assets), \
             patch.object(self.local.homebrew, "api", return_value={"object": {"sha": "f" * 40}}):
            with self.assertRaisesRegex(ValueError, "main changed"):
                self.local.release_from_main(self.repo, ACCOUNT, publish=True)
        self.assertEqual(self.remote_tags(), "")

    def test_incomplete_release_is_left_for_recovery(self):
        with patch.object(self.local, "existing_release", return_value=dict(self.release, assets=[])), \
             patch.object(self.local, "build_release") as build:
            with self.assertRaisesRegex(ValueError, "incomplete"):
                self.local.release_from_main(self.repo, ACCOUNT, publish=True)
        build.assert_not_called()
        self.assertEqual(self.remote_tags(), "")

    def test_archive_checksum_must_match_before_publication(self):
        self.dist.mkdir()
        digest = hashlib.sha256(b"archive").hexdigest()
        for name in ARCHIVES:
            (self.dist / name).write_bytes(b"archive")
        (self.dist / "checksums.txt").write_text("\n".join(f"{digest}  {name}" for name in ARCHIVES))
        self.assertEqual(set(self.local.verified_assets(self.dist, VERSION)), set(self.assets))
        (self.dist / ARCHIVES[0]).write_bytes(b"corrupt archive")
        with self.assertRaisesRegex(ValueError, ARCHIVES[0]):
            self.local.verified_assets(self.dist, VERSION)

    def test_formula_validation_failure_prevents_tap_publication(self):
        head = "e" * 40
        with patch.object(self.local.homebrew, "release_formula", return_value="verified formula"), \
             patch.object(self.local.homebrew, "prepare_update", return_value={"changed": True, "head_sha": head}), \
             patch.object(self.local, "validate_formula", side_effect=ValueError("brew test failed")) as validate, \
             patch.object(self.local.homebrew, "publish_update") as publish:
            with self.assertRaisesRegex(ValueError, "brew test failed"):
                self.local.publish_tap(TAG, self.commit)
        validate.assert_called_once_with(head, VERSION, self.commit)
        publish.assert_not_called()

    def test_brew_failure_restores_the_previous_tap_branch(self):
        self.git("switch", "-c", "formula-candidate")
        self.git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "Formula candidate")
        head = self.git("rev-parse", "HEAD")
        self.git("switch", "main")
        self.git("push", "origin", "formula-candidate")
        original_run = self.local.run
        original_subprocess_run = subprocess.run

        def run(*args, **kwargs):
            if args[0] == "brew":
                if args[1] == "--repository":
                    return str(self.repo)
                if args[1] == "list":
                    return ""
                if args[1] == "test":
                    self.assertEqual(self.git("rev-parse", "HEAD"), head)
                    self.assertEqual(self.git("branch", "--show-current"), "")
                    raise subprocess.CalledProcessError(1, args)
                self.assertIn(args[1], ("tap", "install"))
                return None
            if "fetch" in args:
                return original_run("git", "fetch", "--no-tags", "origin", head, **kwargs)
            return original_run(*args, **kwargs)

        def subprocess_run(args, **kwargs):
            if args == ["brew", "command", "trust"]:
                return subprocess.CompletedProcess(args, 1)
            return original_subprocess_run(args, **kwargs)

        with patch.object(self.local, "run", side_effect=run), patch.object(subprocess, "run", side_effect=subprocess_run):
            with self.assertRaises(subprocess.CalledProcessError):
                self.local.validate_formula(head, VERSION, self.commit)
        self.assertEqual(self.git("branch", "--show-current"), "main")
        self.assertEqual(self.git("rev-parse", "HEAD"), self.commit)
