#!/usr/bin/env python3
"""Build release downloads and repack macOS and Windows bundles."""

import argparse
import gzip
import re
import shutil
import tarfile
import tempfile
import zipfile
from pathlib import Path, PurePosixPath

ROOT = Path(__file__).resolve().parents[1]

REQUIRED_LINUX_FILES = {
    "usr/bin/glesha",
    "usr/share/man/man1/glesha.1.gz",
    "usr/share/doc/glesha/install.txt",
    "usr/share/licenses/glesha/LICENSE",
    "usr/share/doc/glesha/config-sample.toml",
}
PLATFORM_BINARIES = {
    ("macos", "amd64"): ("macos-amd64", "macos-amd64.tar.gz"),
    ("macos", "arm64"): ("macos-arm64", "macos-arm64.tar.gz"),
    ("windows", "amd64"): ("windows-amd64.exe", "windows-amd64.zip"),
}


def validate_linux_archive(archive: Path) -> None:
    names = set()
    files = set()
    with tarfile.open(archive, "r:gz") as source:
        for member in source:
            path = PurePosixPath(member.name)
            if (
                path.is_absolute() or ".." in path.parts
                or not (member.isfile() or member.isdir())
                or (path.parts and path.parts[0] != "usr")
            ):
                raise ValueError(f"Unexpected archive member: {member.name}")
            name = str(path)
            if name in names:
                raise ValueError(f"Duplicate archive member: {member.name}")
            names.add(name)
            if member.isfile():
                files.add(name)
    if not REQUIRED_LINUX_FILES.issubset(files):
        raise ValueError("Release archive is missing installation assets")


def write_platform_archive(root: Path, platform: str, archive: Path) -> Path:
    temporary = archive.with_name(archive.name + ".tmp")
    try:
        files = sorted(path for path in root.rglob("*") if path.is_file())
        if platform == "windows":
            with zipfile.ZipFile(temporary, "w", compression=zipfile.ZIP_DEFLATED) as bundle:
                for path in files:
                    member = zipfile.ZipInfo(path.relative_to(root).as_posix(), (1980, 1, 1, 0, 0, 0))
                    member.compress_type = zipfile.ZIP_DEFLATED
                    member.external_attr = (0o100000 | path.stat().st_mode & 0o777) << 16
                    with path.open("rb") as body, bundle.open(member, "w") as output:
                        shutil.copyfileobj(body, output)
        else:
            with temporary.open("wb") as output:
                with gzip.GzipFile(filename="", mode="wb", fileobj=output, mtime=0) as compressed:
                    with tarfile.open(fileobj=compressed, mode="w|") as bundle:
                        for path in files:
                            member = bundle.gettarinfo(str(path), arcname=path.relative_to(root).as_posix())
                            member.uid = member.gid = 0
                            member.uname = member.gname = "root"
                            member.mtime = 0
                            with path.open("rb") as body:
                                bundle.addfile(member, body)
        temporary.replace(archive)
    finally:
        temporary.unlink(missing_ok=True)
    return archive


def stage_platform_root(root: Path, platform: str, binary: Path, assets: Path) -> None:
    (root / "bin").mkdir(parents=True)
    (root / "share/doc/glesha").mkdir(parents=True)
    man = root / "share/man/man1"
    man.mkdir(parents=True)

    executable = root / "bin" / ("glesha.exe" if platform == "windows" else "glesha")
    shutil.copyfile(binary, executable)
    executable.chmod(0o755)
    shutil.copyfile(assets / "LICENSE", root / "LICENSE")
    (root / "LICENSE").chmod(0o644)
    shutil.copyfile(assets / "config-sample.toml", root / "share/doc/glesha/config-sample.toml")
    (root / "share/doc/glesha/config-sample.toml").chmod(0o644)
    shutil.copyfile(assets / "packaging" / f"install-{platform}.txt", root / "install.txt")
    (root / "install.txt").chmod(0o644)
    for page in sorted((assets / "man").glob("*.1")):
        destination = man / page.name
        shutil.copyfile(page, destination)
        destination.chmod(0o644)


def prepare_platform_archive(
    source: Path,
    platform: str,
    architecture: str,
    version: str,
    *,
    binary: Path | None = None,
    install_text: Path | None = None,
) -> Path:
    validate_linux_archive(source)
    archive = source.parent / f"glesha_{version}_{platform}_{architecture}.{'zip' if platform == 'windows' else 'tar.gz'}"
    with tempfile.TemporaryDirectory(prefix="glesha-package-") as directory:
        root = Path(directory)
        with tarfile.open(source, "r:gz") as bundle:
            for member in bundle:
                path = PurePosixPath(member.name)
                if path.is_absolute() or ".." in path.parts or not (member.isfile() or member.isdir()):
                    raise ValueError(f"Unexpected archive member: {member.name}")
                target = root.joinpath(*path.parts[1:])
                if member.isdir():
                    target.mkdir(parents=True, exist_ok=True)
                else:
                    target.parent.mkdir(parents=True, exist_ok=True)
                    with bundle.extractfile(member) as body, target.open("wb") as output:
                        shutil.copyfileobj(body, output)
                    target.chmod(member.mode)
        (root / "bin/glesha").unlink()
        if binary is None:
            binary = Path.cwd() / ("glesha-windows.exe" if platform == "windows" else "glesha-macos")
        destination = root / "bin" / ("glesha.exe" if platform == "windows" else "glesha")
        shutil.copyfile(binary, destination)
        destination.chmod(0o755)
        if install_text is None:
            install_text = Path(__file__).with_name(f"install-{platform}.txt")
        shutil.copyfile(install_text, root / "install.txt")
        (root / "install.txt").chmod(0o644)
        (root / "share/doc/glesha/install.txt").unlink()
        (root / "share/licenses/glesha/LICENSE").replace(root / "LICENSE")
        for page in (root / "share/man/man1").glob("*.1.gz"):
            page.with_suffix("").write_bytes(gzip.decompress(page.read_bytes()))
            page.unlink()
        write_platform_archive(root, platform, archive)
    print(f"Prepared {platform} archive: {archive.name}")
    return archive


def prepare_downloads(version: str, binaries: Path, output: Path, assets: Path = ROOT) -> None:
    if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9.+_-]*", version):
        raise ValueError("Expected a valid VERSION")
    output.mkdir(parents=True, exist_ok=True)

    for name in ("linux-amd64", "linux-arm64"):
        destination = output / name
        shutil.copyfile(binaries / name, destination)
        destination.chmod(0o755)
    for source, name, mode in (
        (assets / "LICENSE", "LICENSE", 0o644),
        (assets / "config-sample.toml", "config-sample.toml", 0o644),
        (assets / "packaging/install.txt", "install.txt", 0o644),
    ):
        destination = output / name
        shutil.copyfile(source, destination)
        destination.chmod(mode)
    man = output / "man"
    man.mkdir(exist_ok=True)
    for page in sorted((assets / "man").glob("*.1")):
        destination = man / page.name
        shutil.copyfile(page, destination)
        destination.chmod(0o644)

    # The website installer expects the original archive names and plain man pages.
    for arch in ("amd64", "arm64"):
        with tempfile.TemporaryDirectory(prefix="glesha-linux-") as directory:
            root = Path(directory)
            for source, target in (
                (output / f"linux-{arch}", "usr/bin/glesha"),
                (output / "LICENSE", "usr/share/licenses/glesha/LICENSE"),
                (output / "config-sample.toml", "usr/share/doc/glesha/config-sample.toml"),
            ):
                (root / target).parent.mkdir(parents=True, exist_ok=True)
                shutil.copy(source, root / target)
            shutil.copytree(man, root / "usr/share/man/man1")
            text = (output / "install.txt").read_text().replace("_linux_ARCH", "_ARCH").replace(".1.gz", ".1")
            (root / "usr/share/doc/glesha/install.txt").write_text(text)
            write_platform_archive(root, "linux", output / f"installer-{arch}.tar.gz")

    for (platform, architecture), (binary_name, archive_name) in PLATFORM_BINARIES.items():
        with tempfile.TemporaryDirectory(prefix="glesha-package-") as directory:
            root = Path(directory)
            stage_platform_root(root, platform, binaries / binary_name, assets)
            write_platform_archive(root, platform, output / archive_name)
        print(f"Prepared {platform} archive: {archive_name}")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--downloads", action="store_true", help="stage package assets and platform archives")
    parser.add_argument("--version")
    parser.add_argument("--binaries", type=Path)
    parser.add_argument("--output", type=Path, default=Path("/output"))
    parser.add_argument("--assets", type=Path, default=ROOT)
    args = parser.parse_args()
    if not args.downloads:
        parser.error("only --downloads mode is supported")
    if not args.version or args.binaries is None:
        parser.error("--downloads requires --version and --binaries")
    prepare_downloads(args.version, args.binaries, args.output, args.assets)


if __name__ == "__main__":
    main()
