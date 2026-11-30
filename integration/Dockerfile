# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

FROM ubuntu:24.04

ARG RUNNER_UID=1000
ARG RUNNER_GID=1000

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        acl \
        apparmor \
        bash \
        ca-certificates \
        curl \
        gcc-aarch64-linux-gnu \
        gpg \
        iproute2 \
        ipxe-qemu \
        openssh-client \
        qemu-efi-aarch64 \
        qemu-system-arm \
        qemu-system-x86 \
        qemu-user-static \
        qemu-utils \
        socat \
        sudo \
        tar \
        uidmap \
        util-linux \
        wireguard-tools \
        xorriso \
    && curl -fsSL https://apt.releases.hashicorp.com/gpg \
        | gpg --dearmor --yes --output /usr/share/keyrings/hashicorp-archive-keyring.gpg \
    && printf 'deb [arch=%s signed-by=/usr/share/keyrings/hashicorp-archive-keyring.gpg] https://apt.releases.hashicorp.com noble main\n' \
        "$(dpkg --print-architecture)" \
        >/etc/apt/sources.list.d/hashicorp.list \
    && apt-get update \
    && apt-get install -y --no-install-recommends packer \
    && rm -rf /var/lib/apt/lists/*

RUN existing_group="$(getent group "${RUNNER_GID}" | cut -d: -f1 || true)" \
    && if [ -n "${existing_group}" ]; then \
        groupmod --new-name runner "${existing_group}"; \
    else \
        groupadd --gid "${RUNNER_GID}" runner; \
    fi \
    && existing_user="$(getent passwd "${RUNNER_UID}" | cut -d: -f1 || true)" \
    && if [ -n "${existing_user}" ]; then \
        usermod --login runner --home /home/runner --move-home \
            --shell /bin/bash --gid "${RUNNER_GID}" "${existing_user}"; \
    else \
        useradd --uid "${RUNNER_UID}" --gid "${RUNNER_GID}" \
            --create-home --shell /bin/bash runner; \
    fi \
    && usermod --add-subuids 100000-165535 --add-subgids 100000-165535 runner \
    && install -d -o runner -g runner -m 0700 /home/runner/.config \
    && install -d -o runner -g runner -m 0700 /tmp/vm-integration-runtime

ENV HOME=/home/runner
ENV XDG_CONFIG_HOME=/home/runner/.config
ENV XDG_RUNTIME_DIR=/tmp/vm-integration-runtime

USER runner
WORKDIR /home/runner

CMD ["bash"]
