"""Check the release configuration preserves Glesha's assets and channels."""

import tomllib
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
MAN_PAGES = {
    "glesha-archive", "glesha-browse", "glesha-catalog", "glesha-check",
    "glesha-cleanup", "glesha-configure", "glesha-create", "glesha-decrypt",
    "glesha-delete", "glesha-download", "glesha-extract", "glesha-help",
    "glesha-history", "glesha-import", "glesha-list", "glesha-move",
    "glesha-restore", "glesha-retry", "glesha-run", "glesha-state",
    "glesha-status", "glesha-storage-class", "glesha-undelete",
    "glesha-upload", "glesha-version", "glesha",
}


class ReleaseConfigTests(unittest.TestCase):
    def setUp(self):
        self.config = tomllib.loads((ROOT / "release.toml").read_text())

    def test_pins_yesb_and_package_root_stage(self):
        self.assertEqual(self.config["yesb"], "0.3.2")
        project = self.config["project"]
        self.assertEqual(project["id"], "glesha")
        self.assertEqual(project["version_file"], "version.txt")
        self.assertEqual(project["license_file"], "LICENSE")
        build = self.config["build"]
        self.assertEqual(build["dockerfile"], "Dockerfile.package")
        self.assertEqual(build["context"], "artifacts")
        self.assertEqual(build["platforms"], ["linux/amd64", "linux/arm64"])
        package = self.config["packages"]["glesha"]
        self.assertEqual(package["stage"], "glesha")
        self.assertIn("deb", package)
        self.assertIn("rpm", package)
        self.assertIn("archive", package)
        self.assertNotIn("apk", package)

    def test_artifacts_preserve_download_names(self):
        artifacts = self.config["artifacts"]
        self.assertEqual(
            (artifacts["macos_amd64"]["file"], artifacts["macos_amd64"]["source"]),
            ("glesha_{version}_macos_amd64.tar.gz", "artifacts/macos-amd64.tar.gz"),
        )
        self.assertEqual(
            (artifacts["macos_arm64"]["file"], artifacts["macos_arm64"]["source"]),
            ("glesha_{version}_macos_arm64.tar.gz", "artifacts/macos-arm64.tar.gz"),
        )
        self.assertEqual(
            (artifacts["windows_amd64"]["file"], artifacts["windows_amd64"]["source"]),
            ("glesha_{version}_windows_amd64.zip", "artifacts/windows-amd64.zip"),
        )

    def test_publishes_downloads_and_github_release_assets(self):
        bucket = self.config["bucket"]
        self.assertEqual(bucket["url"], "https://packages.toxdes.com")
        self.assertEqual(bucket["origin"], "toxdes")
        self.assertEqual(bucket["label"], "Toxdes")
        self.assertEqual(
            bucket["artifacts"],
            ["archive", "installer_amd64", "installer_arm64", "macos_amd64", "macos_arm64", "windows_amd64"],
        )
        github = self.config["github"]
        self.assertEqual(github["tag"], "v{version}")
        self.assertEqual(
            github["artifacts"],
            ["deb", "rpm", "archive", "installer_amd64", "installer_arm64", "macos_amd64", "macos_arm64", "windows_amd64"],
        )

    def test_repositories_keep_existing_bucket_history(self):
        for target in ("apt", "rpm"):
            with self.subTest(target=target):
                repository = self.config["repositories"][target]
                self.assertEqual(repository, {"from": "bucket", "history": "bucket"})

    def test_aur_and_homebrew_repo_channels(self):
        aur = self.config["packages"]["glesha"]["aur"]
        self.assertEqual(aur["maintainer"], "toxdes <hi@toxdes.com>")
        self.assertEqual(aur["source"]["recipe"], "PKGBUILD.source")
        self.assertEqual(aur["git"]["recipe"], "PKGBUILD")
        self.assertEqual(aur["bin"]["from"], "bucket")
        homebrew = self.config["packages"]["glesha"]["homebrew"]
        self.assertEqual(homebrew["tap"], "toxdes/tap")
        self.assertEqual(homebrew["from"], "bucket")
        self.assertEqual(homebrew["formula"], "glesha")
        self.assertEqual(homebrew["binary"], "bin/glesha")
        self.assertEqual(
            homebrew["archives"],
            {"macos_amd64": "macos_amd64", "macos_arm64": "macos_arm64"},
        )
        assets = {asset["source"] for asset in homebrew["assets"]}
        self.assertEqual(
            assets,
            {f"share/man/man1/{name}.1" for name in MAN_PAGES},
        )


if __name__ == "__main__":
    unittest.main()
