FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends openssh-server python3 \
    && rm -rf /var/lib/apt/lists/* && rm -f /etc/ssh/ssh_host_* \
    && useradd -m -s /bin/sh fixture && passwd -d fixture \
    && mkdir -p /run/sshd
CMD ["sleep", "infinity"]
