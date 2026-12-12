FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends openssh-server python3 git \
    && rm -rf /var/lib/apt/lists/* && rm -f /etc/ssh/ssh_host_* \
    && useradd -m -s /bin/sh fixture && passwd -d fixture \
    && mkdir -p /run/sshd && install -d -m 700 -o fixture -g fixture /home/fixture/.ssh \
    && printf '%s\n' 'Port 22' 'ListenAddress 0.0.0.0' 'HostKey /run/fixture-key' \
        'PidFile /run/fixture-sshd.pid' 'AllowUsers fixture' 'AuthenticationMethods publickey' \
        'PasswordAuthentication no' 'KbdInteractiveAuthentication no' 'UsePAM no' > /etc/ssh/fixture.conf
CMD ["sleep", "infinity"]
