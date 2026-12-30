"""TestContainerFirewall runs this as root in the lab VM: firewall.py <rules file> <check>...

It makes a small network of namespaces with the same names and ports as a server: a router with the rules and
with port forwarding like Docker's, one server behind it, and three clients. Each check is
<client>:<protocol>:<address>:<port>, and the output has one line for each: the check and "answers" or "refused".
The checks "limit" and "quic" count connections instead.
"""

import os
import selectors
import socket
import subprocess
import sys
import threading
import time

PUBLIC, PRIVATE, SERVER = "203.0.113.1", "100.64.0.1", "172.30.99.2"
# Name of the client: its interface on the router, the router's address and its own.
CLIENTS = {
    "one": ("public0", "198.51.100.1", "198.51.100.2"),
    "two": ("public1", "198.51.100.5", "198.51.100.6"),
    "private": ("private0", PRIVATE, "100.64.0.2"),
}
FORWARDED = {80: 8080, 443: 8443, 2222: 2222, 3000: 3000}
PREFIX = f"giteon-test-{os.getpid()}-"


def sh(command, **kwargs):
    subprocess.run(command, shell=True, check=True, **kwargs)


def enter(name):
    """New sockets of this thread belong to that namespace from now on."""
    with open(f"/run/netns/{PREFIX}{name}") as ns:
        os.setns(ns.fileno(), os.CLONE_NEWNET)


def link(name, interface, router_address, address):
    sh(f"""ip netns add {PREFIX}{name}
           ip -n {PREFIX}router link add {interface} type veth peer name eth0 netns {PREFIX}{name}
           ip -n {PREFIX}router addr add {router_address}/30 dev {interface}
           ip -n {PREFIX}router link set {interface} up
           ip -n {PREFIX}{name} addr add {address}/30 dev eth0
           ip -n {PREFIX}{name} link set eth0 up
           ip -n {PREFIX}{name} route add default via {router_address}""")


def serve():
    """Sends everything back, on every port."""
    enter("server")
    events = selectors.DefaultSelector()
    for port in FORWARDED.values():
        tcp = socket.create_server(("", port), backlog=1000)
        udp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        udp.bind(("", port))
        events.register(tcp, selectors.EVENT_READ, "accept")
        events.register(udp, selectors.EVENT_READ, "udp")
    ready.set()
    while True:
        for key, _ in events.select():
            if key.data == "accept":
                events.register(key.fileobj.accept()[0], selectors.EVENT_READ, "tcp")
            elif key.data == "udp":
                key.fileobj.sendto(*key.fileobj.recvfrom(100))
            elif data := key.fileobj.recv(100):
                key.fileobj.sendall(data)
            else:
                events.unregister(key.fileobj)
                key.fileobj.close()


def connect(client, protocol, address, port):
    """Returns a socket that got its bytes back, or None."""
    enter(client)
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM if protocol == "tcp" else socket.SOCK_DGRAM)
    s.settimeout(1.5)
    try:
        s.connect((address, int(port)))
        s.sendall(b"hello")
        if s.recv(100) == b"hello":
            return s
    except TimeoutError:
        pass
    s.close()
    return None


def limit():
    """The most connections that one address gets, over all ports, and what the others get at that moment."""
    held = []
    while len(held) < 1000:
        port = (80, 443, 2222)[len(held) % 3]
        s = connect("one", "tcp", PUBLIC, port)
        if s is None:
            break
        held.append(s)
    result = [f"one address gets {len(held)}"]
    checks = [("the same over HTTP/3", "one", "udp"), ("another address", "two", "tcp")]
    for what, client, protocol in checks:
        result.append(f"{what} {'answers' if connect(client, protocol, PUBLIC, 443) else 'refused'}")
    for s in held:
        s.close()
    result.append(f"afterwards {'answers' if connect('one', 'tcp', PUBLIC, 443) else 'refused'}")
    return ", ".join(result)


def quic():
    """How many of 300 packets that begin a QUIC connection get through at once. They have the first bit set."""
    def sent(client, first):
        s = connect(client, "udp", PUBLIC, 443)
        s.setblocking(False)
        answers = 0
        for i in range(400):
            if i < 300:
                s.send(bytes([first, 0]))
            time.sleep(0.001)
            try:
                while s.recv(100):
                    answers += 1
            except BlockingIOError:
                pass
        return "about 100" if 100 <= answers <= 120 else answers

    return (f"one address begins {sent('one', 0xC0)}, goes on with {sent('one', 0x40)}, another begins {sent('two', 0xC0)}, "
            f"over TCP the first {'answers' if connect('one', 'tcp', PUBLIC, 443) else 'refused'}")


ready = threading.Event()
try:
    sh(f"ip netns add {PREFIX}router && ip -n {PREFIX}router link set lo up && ip -n {PREFIX}router addr add {PUBLIC}/32 dev lo")
    for client, addresses in CLIENTS.items():
        link(client, *addresses)
    link("server", "br-test", "172.30.99.1", SERVER)
    nat = "".join(
        f"ip daddr {{ {PUBLIC}, {PRIVATE} }} {protocol} dport {outside} dnat to {SERVER}:{inside}\n"
        for outside, inside in FORWARDED.items() for protocol in ("tcp", "udp"))
    router = f"ip netns exec {PREFIX}router"
    sh(f"{router} sysctl -qw net.ipv4.ip_forward=1")
    sh(f"{router} nft -f -", text=True,
       input=f"table ip nat {{\nchain pre {{\ntype nat hook prerouting priority dstnat;\n{nat}}}\n}}\n")
    sh(f"{router} nft -f {sys.argv[1]}")
    threading.Thread(target=serve, daemon=True).start()
    if not ready.wait(10):
        sys.exit("the server did not start")
    for check in sys.argv[2:]:
        special = {"limit": limit, "quic": quic}.get(check)
        print(check, special() if special else "answers" if connect(*check.split(":")) else "refused")
finally:
    for name in ("router", "server", *CLIENTS):
        subprocess.run(["ip", "netns", "del", PREFIX + name], stderr=subprocess.DEVNULL)
