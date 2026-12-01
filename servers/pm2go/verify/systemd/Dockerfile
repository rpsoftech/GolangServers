# Debian with systemd as PID 1, to run `pm2go startup` for real.
FROM debian:12-slim
RUN apt-get update && apt-get install -y --no-install-recommends systemd systemd-sysv curl jq procps ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && rm -f /lib/systemd/system/multi-user.target.wants/* /etc/systemd/system/*.wants/* \
    /lib/systemd/system/local-fs.target.wants/* /lib/systemd/system/sockets.target.wants/*udev* \
    /lib/systemd/system/sockets.target.wants/*initctl* /lib/systemd/system/basic.target.wants/* \
    /lib/systemd/system/anaconda.target.wants/*
COPY bin/pm2go bin/app /usr/local/bin/
STOPSIGNAL SIGRTMIN+3
CMD ["/lib/systemd/systemd"]
