# A Debian machine with systemd as PID 1, to test install.sh, uninstall.sh and shutdown handling.
# sudo is there so the installer's shutdown rule for the power module is set up and checked.
FROM debian:13
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      systemd systemd-sysv dbus sudo curl iproute2 ca-certificates procps python3 && \
    apt-get clean && rm -rf /var/lib/apt/lists/*
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
