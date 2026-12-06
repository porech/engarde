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


def managed_device(binary, node, ip, server_key=None, paths=(), server_ip=""):
    docker("cp", str(binary), node + ":/usr/bin/wg-engarde")
    # Keep the generated private key within its disposable host.
    inside(
        node, "sh", "-ec",
        'umask 077; { echo "[Interface]"; printf "PrivateKey = "; wg genkey; '
        'printf "Address = %s/24\\nListenPort = 51820\\n" "$1"; '
        'if [ -n "$2" ]; then printf "[Peer]\\nPublicKey = %s\\nAllowedIPs = %s/32\\nEndpoint = %s\\n" "$2" "$3" "$4"; fi; } >/tmp/wg0.conf',
        "sh", ip, server_key or "", server_ip, paths[0] if paths else "",
    )
    args = [item for path in paths[1:] for item in ("--extra-path", path)]
    inside(node, "wg-engarde", "up", *args, "/tmp/wg0.conf")
    inside(node, "sh", "-ec", "pidof wg-engarde > /tmp/wg.pid")
    return inside(node, "wg", "show", "wg0", "public-key")
