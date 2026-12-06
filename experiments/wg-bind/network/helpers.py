import json
import subprocess
import time

IMAGE = "engarde-v2-nettest-local"


def command(*args, **kwargs):
    return subprocess.check_output(args, text=True, **kwargs).strip()


def docker(*args, **kwargs):
    return command("docker", *args, **kwargs)


def inside(node, *args, **kwargs):
    return docker("exec", node, *args, **kwargs)


def address(node, network):
    networks = json.loads(
        docker("inspect", "-f", "{{json .NetworkSettings.Networks}}", node)
    )
    return networks[network]["IPAddress"]


def wait_for(check, description, timeout=12):
    start = time.monotonic()
    while time.monotonic() - start < timeout:
        try:
            if check():
                return time.monotonic() - start
        except subprocess.CalledProcessError:
            pass
        time.sleep(0.1)
    raise AssertionError("timed out waiting for " + description)
