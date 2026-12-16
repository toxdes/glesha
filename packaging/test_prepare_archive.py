"""Check release layouts and platform-specific installation assets."""

import contextlib
import gzip
import io
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path

from prepare_archive import prepare_downloads, prepare_platform_archive, validate_linux_archive


class ArchiveTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.source = self.root / "glesha_0.5.1_linux_amd64.tar.gz"
        man = gzip.compress(b".TH GLESHA 1\n", 9, mtime=0)
        files = {
            "usr/bin/glesha": b"linux executable",
            "usr/share/man/man1/glesha.1.gz": man,
            "usr/share/doc/glesha/config-sample.toml": b"[archive]\n",
            "usr/share/doc/glesha/install.txt": b"Linux instructions",
            "usr/share/licenses/glesha/LICENSE": b"MIT",
        }
        with tarfile.open(self.source, "w:gz") as bundle:
            for name, data in files.items():
                member = tarfile.TarInfo(name)
                member.size = len(data)
                member.mode = 0o755 if name.endswith("/glesha") else 0o644
                bundle.addfile(member, io.BytesIO(data))
        validate_linux_archive(self.source)
        (self.root / "glesha-macos").write_bytes(b"macos executable")
        (self.root / "glesha-windows.exe").write_bytes(b"windows executable")

    def test_platform_bundles_have_correct_binary_and_assets(self):
        for platform, arch in (("macos", "amd64"), ("macos", "arm64"), ("windows", "amd64")):
            with self.subTest(platform=platform, arch=arch), contextlib.chdir(self.root):
                archive = prepare_platform_archive(self.source, platform, arch, "0.5.1")
                if platform == "windows":
                    with zipfile.ZipFile(archive) as bundle:
                        self.assertNotIn("bin/glesha", bundle.namelist())
                        self.assertEqual(bundle.read("bin/glesha.exe"), b"windows executable")
                        self.assertIn(b"Windows x64", bundle.read("install.txt"))
                        self.assertEqual(bundle.read("LICENSE"), b"MIT")
                        self.assertIn("share/man/man1/glesha.1", bundle.namelist())
                        info = bundle.getinfo("bin/glesha.exe")
                        self.assertEqual((info.external_attr >> 16) & 0o777, 0o755)
                else:
                    with tarfile.open(archive) as bundle:
                        self.assertEqual(bundle.extractfile("bin/glesha").read(), b"macos executable")
                        self.assertEqual(bundle.getmember("bin/glesha").mode, 0o755)
                        self.assertIn(b"macOS", bundle.extractfile("install.txt").read())
                        self.assertIn("share/man/man1/glesha.1", bundle.getnames())
                        self.assertNotIn("share/licenses/glesha/LICENSE", bundle.getnames())
                        self.assertNotIn("share/doc/glesha/install.txt", bundle.getnames())
                with tarfile.open(self.source) as bundle:
                    self.assertEqual(bundle.extractfile("usr/bin/glesha").read(), b"linux executable")

    def test_validation_and_platform_packaging_preserve_linux_bytes(self):
        original = self.source.read_bytes()
        validate_linux_archive(self.source)
        with contextlib.chdir(self.root):
            prepare_platform_archive(self.source, "macos", "amd64", "0.5.1")
        self.assertEqual(self.source.read_bytes(), original)

    def test_nonstandard_linux_entries_are_rejected_without_mutation(self):
        original = self.source.read_bytes()
        for name, kind in (
            ("bin/glesha", tarfile.REGTYPE),
            ("LICENSE", tarfile.REGTYPE),
            ("/usr/bin/escaped", tarfile.REGTYPE),
            ("usr/../escaped", tarfile.REGTYPE),
            ("usr/bin/link", tarfile.SYMTYPE),
            ("usr/bin/hardlink", tarfile.LNKTYPE),
        ):
            with self.subTest(name=name, kind=kind):
                with tarfile.open(fileobj=io.BytesIO(original), mode="r:gz") as bundle:
                    members = [(member, bundle.extractfile(member).read()) for member in bundle if member.isfile() or member.isdir()]
                with tarfile.open(self.source, "w:gz") as bundle:
                    for member, data in members:
                        bundle.addfile(member, io.BytesIO(data))
                    member = tarfile.TarInfo(name)
                    member.type = kind
                    member.linkname = "glesha" if kind != tarfile.REGTYPE else ""
                    bundle.addfile(member)
                invalid = self.source.read_bytes()
                with self.assertRaises(ValueError):
                    validate_linux_archive(self.source)
                self.assertEqual(self.source.read_bytes(), invalid)

    def test_failed_packaging_preserves_existing_archive(self):
        archive = self.root / "glesha_0.5.1_macos_amd64.tar.gz"
        archive.write_bytes(b"previous build")
        (self.root / "glesha-macos").unlink()
        with contextlib.chdir(self.root), self.assertRaises(FileNotFoundError):
            prepare_platform_archive(self.source, "macos", "amd64", "0.5.1")
        self.assertEqual(archive.read_bytes(), b"previous build")
        self.assertFalse(archive.with_name(archive.name + ".tmp").exists())

    def test_traversal_is_rejected(self):
        with tarfile.open(self.source, "w:gz") as bundle:
            member = tarfile.TarInfo("../escaped")
            member.size = 1
            bundle.addfile(member, io.BytesIO(b"x"))
        with contextlib.chdir(self.root), self.assertRaises(ValueError):
            prepare_platform_archive(self.source, "macos", "amd64", "0.5.1")
        self.assertFalse((self.root.parent / "escaped").exists())


class DownloadsTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.assets = self.root / "assets"
        (self.assets / "man").mkdir(parents=True)
        (self.assets / "packaging").mkdir()
        (self.assets / "LICENSE").write_bytes(b"MIT")
        (self.assets / "config-sample.toml").write_bytes(b"[archive]\n")
        (self.assets / "man/glesha.1").write_bytes(b".TH GLESHA 1\n")
        (self.assets / "man/glesha-check.1").write_bytes(b".TH GLESHA-CHECK 1\n")
        (self.assets / "packaging/install.txt").write_bytes(b"Linux instructions")
        (self.assets / "packaging/install-macos.txt").write_bytes(b"macOS instructions")
        (self.assets / "packaging/install-windows.txt").write_bytes(b"Windows x64 instructions")
        self.binaries = self.root / "binaries"
        self.binaries.mkdir()
        for name in ("linux-amd64", "linux-arm64", "macos-amd64", "macos-arm64", "windows-amd64.exe"):
            (self.binaries / name).write_bytes(f"{name} executable".encode())

    def test_downloads_stages_package_assets_and_platform_archives(self):
        first = self.root / "first"
        second = self.root / "second"
        prepare_downloads("0.5.1", self.binaries, first, self.assets)
        prepare_downloads("0.5.1", self.binaries, second, self.assets)

        self.assertEqual((first / "linux-amd64").read_bytes(), b"linux-amd64 executable")
        self.assertEqual((first / "linux-amd64").stat().st_mode & 0o777, 0o755)
        self.assertEqual((first / "linux-arm64").stat().st_mode & 0o777, 0o755)
        self.assertEqual((first / "install.txt").read_bytes(), b"Linux instructions")
        self.assertEqual((first / "install.txt").stat().st_mode & 0o777, 0o644)
        self.assertEqual((first / "man/glesha.1").read_bytes(), b".TH GLESHA 1\n")
        self.assertEqual((first / "man/glesha.1").stat().st_mode & 0o777, 0o644)
        for arch in ("amd64", "arm64"):
            with tarfile.open(first / f"installer-{arch}.tar.gz") as bundle:
                self.assertEqual(bundle.getmember("usr/bin/glesha").mode, 0o755)
                self.assertIn("usr/share/man/man1/glesha.1", bundle.getnames())
        for name in ("macos-amd64.tar.gz", "macos-arm64.tar.gz", "windows-amd64.zip"):
            self.assertEqual((first / name).read_bytes(), (second / name).read_bytes())

        for platform, arch in (("macos", "amd64"), ("macos", "arm64")):
            with tarfile.open(first / f"{platform}-{arch}.tar.gz") as bundle:
                names = set(bundle.getnames())
                self.assertEqual(names, {
                    "LICENSE", "bin/glesha", "install.txt",
                    "share/doc/glesha/config-sample.toml",
                    "share/man/man1/glesha-check.1",
                    "share/man/man1/glesha.1",
                })
                self.assertEqual(bundle.extractfile("bin/glesha").read(), f"{platform}-{arch} executable".encode())
                self.assertEqual(bundle.getmember("bin/glesha").mode, 0o755)
                self.assertIn(b"macOS instructions", bundle.extractfile("install.txt").read())
                self.assertEqual(
                    bundle.extractfile("share/man/man1/glesha.1").read(),
                    b".TH GLESHA 1\n",
                )

        with zipfile.ZipFile(first / "windows-amd64.zip") as bundle:
            self.assertEqual(set(bundle.namelist()), {
                "LICENSE", "bin/glesha.exe", "install.txt",
                "share/doc/glesha/config-sample.toml",
                "share/man/man1/glesha-check.1",
                "share/man/man1/glesha.1",
            })
            self.assertEqual(bundle.read("bin/glesha.exe"), b"windows-amd64.exe executable")
            self.assertIn(b"Windows x64 instructions", bundle.read("install.txt"))
            info = bundle.getinfo("bin/glesha.exe")
            self.assertEqual((info.external_attr >> 16) & 0o777, 0o755)

    def test_download_macos_archive_matches_linux_archive_repack(self):
        downloads = self.root / "downloads"
        prepare_downloads("0.5.1", self.binaries, downloads, self.assets)
        source = self.root / "glesha_0.5.1_linux_amd64.tar.gz"
        files = {
            "usr/bin/glesha": b"linux executable",
            "usr/share/man/man1/glesha.1.gz": gzip.compress(b".TH GLESHA 1\n", 9, mtime=0),
            "usr/share/man/man1/glesha-check.1.gz": gzip.compress(b".TH GLESHA-CHECK 1\n", 9, mtime=0),
            "usr/share/doc/glesha/config-sample.toml": b"[archive]\n",
            "usr/share/doc/glesha/install.txt": b"Linux instructions",
            "usr/share/licenses/glesha/LICENSE": b"MIT",
        }
        with tarfile.open(source, "w:gz") as bundle:
            for name, data in files.items():
                member = tarfile.TarInfo(name)
                member.size = len(data)
                member.mode = 0o755 if name.endswith("/glesha") else 0o644
                bundle.addfile(member, io.BytesIO(data))
        with contextlib.chdir(self.root):
            repacked = prepare_platform_archive(
                source, "macos", "amd64", "0.5.1",
                binary=self.binaries / "macos-amd64",
                install_text=self.assets / "packaging/install-macos.txt",
            )
        self.assertEqual(repacked.read_bytes(), (downloads / "macos-amd64.tar.gz").read_bytes())


if __name__ == "__main__":
    unittest.main()
