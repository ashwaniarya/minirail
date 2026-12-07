"""Report whether 127.0.0.1 already has a listener on a port.

Exit status is 0 when the port is busy and 1 when it is free, so
run-local.sh can use the script directly in an if statement.

A non-root bind of a privileged port (80, 443) raises EACCES on
macOS. That is not a listener. Docker Desktop can still publish the
port. Only EADDRINUSE, or a successful connect to 127.0.0.1, counts
as busy. The connect catches Cursor, which listens on 127.0.0.1 and
not on every interface.
"""

import errno
import socket
import sys

# How long a connect waits before we treat the port as having no listener.
CONNECT_TIMEOUT_SECONDS = 0.2


def bind_error_means_busy(error):
    """True only when the kernel says another socket already holds the port."""
    return error.errno == errno.EADDRINUSE


def listener_accepts(port):
    """True when something on 127.0.0.1 accepts a TCP connection."""
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    sock.settimeout(CONNECT_TIMEOUT_SECONDS)
    try:
        sock.connect(("127.0.0.1", port))
    except OSError:
        return False
    finally:
        sock.close()
    return True


def port_is_busy(port):
    """True when 127.0.0.1:port has a listener or the address is in use."""
    if listener_accepts(port):
        return True
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        # No SO_REUSEADDR: a Cursor bind on 127.0.0.1 must surface as EADDRINUSE.
        sock.bind(("127.0.0.1", port))
    except OSError as error:
        return bind_error_means_busy(error)
    finally:
        sock.close()
    return False


def main(argv):
    port = int(argv[1])
    return 0 if port_is_busy(port) else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv))
