"""Probe cases for scripts/port_is_busy.py.

A listener on 127.0.0.1 is busy. A free high port is free.
EACCES (macOS non-root bind of port 80) is not busy.
EADDRINUSE is busy.
"""

import errno
import os
import socket
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from port_is_busy import bind_error_means_busy, port_is_busy


class PortIsBusyTest(unittest.TestCase):
    def test_listener_on_loopback_is_busy(self):
        server = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        server.bind(("127.0.0.1", 0))
        server.listen(1)
        port = server.getsockname()[1]
        try:
            self.assertTrue(port_is_busy(port))
        finally:
            server.close()

    def test_free_high_port_is_free(self):
        holder = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        holder.bind(("127.0.0.1", 0))
        port = holder.getsockname()[1]
        holder.close()
        self.assertFalse(port_is_busy(port))

    def test_eacces_is_not_busy(self):
        error = OSError(errno.EACCES, "Permission denied")
        self.assertFalse(bind_error_means_busy(error))

    def test_eaddrinuse_is_busy(self):
        error = OSError(errno.EADDRINUSE, "Address already in use")
        self.assertTrue(bind_error_means_busy(error))

    def test_privileged_port_without_listener_is_free(self):
        """Non-root bind of port 80 raises EACCES on macOS. That is not busy."""
        if hasattr(os, "geteuid") and os.geteuid() == 0:
            self.skipTest("root can bind privileged ports, so EACCES does not happen")
        for port in (80, 81, 79, 1):
            if _accepts(port):
                continue
            self.assertFalse(port_is_busy(port))
            return
        self.skipTest("every sampled privileged port already has a listener")


def _accepts(port):
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    sock.settimeout(0.2)
    try:
        sock.connect(("127.0.0.1", port))
    except OSError:
        return False
    finally:
        sock.close()
    return True


if __name__ == "__main__":
    unittest.main()
