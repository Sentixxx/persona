"""Select an installed stable Apple runtime for the minimum compiler or the iOS deployment floor."""

import argparse
import json
from pathlib import Path
import re
import subprocess
import sys
import time


def select(runtimes, platform="iOS", version="26.0", include_device=False):
    pattern = re.escape(version) + (r"(?:\.[0-9]+)*" if version == "26.0" else "")
    runtime_platform = "xrOS" if platform == "visionOS" else platform
    compatible = []
    for runtime in runtimes:
        installed = runtime.get("version", "")
        identifier = runtime.get("identifier", "")
        name = runtime.get("name", "").lower()
        if (runtime.get("isAvailable") is True
                and identifier.startswith("com.apple.CoreSimulator.SimRuntime." + runtime_platform + "-")
                and re.fullmatch(pattern, installed)
                and "beta" not in name and "release candidate" not in name):
            compatible.append(runtime)
    if not compatible:
        return None
    selected = max(compatible, key=lambda runtime: tuple(int(part) for part in runtime["version"].split(".")))
    if not include_device:
        return selected["identifier"]
    devices = {device.get("identifier") for device in selected.get("supportedDeviceTypes", [])}
    for device in ("com.apple.CoreSimulator.SimDeviceType.Apple-Vision-Pro-4K",
                   "com.apple.CoreSimulator.SimDeviceType.Apple-Vision-Pro"):
        if device in devices:
            return selected["identifier"], device
    return None


def download(platform, version="26.0", attempts=3, pause=10, runner=subprocess.run, sleeper=time.sleep, clock=time.monotonic):
    """Download the pinned platform, retrying failed downloads within the existing 1200-second total budget."""
    command = ["xcodebuild", "-downloadPlatform", platform, "-architectureVariant", "universal"]
    if platform == "visionOS":
        command = ["xcodebuild", "-downloadPlatform", platform, "-architectureVariant", "arm64", "-buildVersion", version]
    elif version != "26.0":
        command = ["xcodebuild", "-downloadPlatform", platform, "-buildVersion", version]
    deadline = clock() + 1200
    for attempt in range(attempts):
        remaining = deadline - clock()
        if remaining <= 0:
            return 124
        try:
            result = runner(command, timeout=max(1, remaining))
        except subprocess.TimeoutExpired:
            return 124
        if result.returncode == 0:
            return 0
        if attempt + 1 < attempts:
            print(f"apple-ci: {platform} runtime download failed; retrying after {pause}s", file=sys.stderr, flush=True)
            sleeper(min(pause, max(0, deadline - clock())))
    return result.returncode or 1


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("runtimes_json", nargs="?")
    parser.add_argument("--download", action="store_true")
    parser.add_argument("--include-device", action="store_true")
    parser.add_argument("--platform", choices=("iOS", "watchOS", "visionOS"), default="iOS")
    parser.add_argument("--version", default="26.0")
    args = parser.parse_args()
    if not re.fullmatch(r"[0-9]+\.[0-9]+(?:\.[0-9]+)?", args.version):
        parser.error("expected a numeric runtime version")
    if args.include_device and (args.platform != "visionOS" or args.download):
        parser.error("--include-device is only for selecting an installed visionOS runtime")
    if args.download:
        if args.runtimes_json is not None:
            parser.error("runtimes_json is not used with --download")
        sys.exit(download(args.platform, args.version))
    if args.runtimes_json is None:
        parser.error("runtimes_json is required unless --download is used")
    selected = select(json.loads(Path(args.runtimes_json).read_text())["runtimes"],
                      args.platform, args.version, args.include_device)
    if not selected:
        suffix = " with a supported Vision Pro device type" if args.include_device else ""
        sys.exit("apple-ci: FAIL no available stable " + args.platform + " " + args.version + " runtime" + suffix)
    if args.include_device:
        print(*selected)
    else:
        print(selected)


if __name__ == "__main__":
    main()
