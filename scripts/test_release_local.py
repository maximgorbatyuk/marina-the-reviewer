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
        tap.assert_called_once_with(TAG, self.commit, ACCOUNT)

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
        tap.assert_called_once_with(TAG, self.commit, ACCOUNT)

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

    def publish_test_formula(self, validation_error=None):
        formula = "verified formula\n"
        original_run = self.local.run

        def run(*args, **kwargs):
            url = f"https://github.com/{self.local.homebrew.TAP}.git"
            args = tuple(str(self.remote) if arg == url else arg for arg in args)
            return original_run(*args, **kwargs)

        def api(path):
            self.assertEqual(path, f"repos/{self.local.homebrew.TAP}/git/ref/heads/main")
            return {"object": {"sha": self.git("ls-remote", "origin", "refs/heads/main").split()[0]}}

        def validate(checkout, head, version, commit):
            self.assertEqual((version, commit), (VERSION, self.commit))
            self.assertEqual(original_run("git", "rev-parse", "HEAD", cwd=checkout, capture=True), head)
            self.assertEqual((checkout / self.local.homebrew.FORMULA).read_text(), formula)
            self.assertEqual(self.git("ls-remote", "--heads", "origin"), f"{self.commit}\trefs/heads/main")
            if validation_error:
                raise validation_error

        with patch.object(self.local, "run", side_effect=run), \
             patch.object(self.local, "validate_formula", side_effect=validate), \
             patch.object(self.local.homebrew, "release_formula", return_value=formula), \
             patch.object(self.local.homebrew, "formula_at", return_value=(None, None)), \
             patch.object(self.local.homebrew, "api", side_effect=api):
            self.local.publish_tap(TAG, self.commit, ACCOUNT)

    def test_formula_publication_pushes_only_the_validated_commit_to_tap_main(self):
        self.publish_test_formula()
        refs = self.git("ls-remote", "--heads", "origin").splitlines()
        self.assertEqual(len(refs), 1)
        head, ref = refs[0].split()
        self.assertEqual(ref, "refs/heads/main")
        self.assertEqual(self.git("--git-dir", str(self.remote), "rev-parse", f"{head}^"), self.commit)
        self.assertEqual(self.git("--git-dir", str(self.remote), "diff-tree", "--no-commit-id", "--name-only", "-r", head), self.local.homebrew.FORMULA)
        self.assertEqual(self.git("rev-parse", "HEAD"), self.commit)

    def test_formula_validation_failure_leaves_tap_main_at_its_previous_commit(self):
        with self.assertRaisesRegex(ValueError, "brew test failed"):
            self.publish_test_formula(ValueError("brew test failed"))
        self.assertEqual(self.git("ls-remote", "--heads", "origin"), f"{self.commit}\trefs/heads/main")
        self.assertEqual(self.git("branch", "--show-current"), "main")
        self.assertEqual(self.git("rev-parse", "HEAD"), self.commit)
