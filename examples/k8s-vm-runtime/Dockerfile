# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

FROM ubuntu:24.04

ARG VM_UID=1000
ARG VM_GID=1000

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        acl \
        apparmor \
        ca-certificates \
        curl \
        dnsmasq-base \
        gpg \
        iproute2 \
        ipxe-qemu \
        openssh-client \
        qemu-system-x86 \
        qemu-utils \
        socat \
        sudo \
        tar \
        uidmap \
        util-linux \
        xorriso \
    && curl -fsSL https://apt.releases.hashicorp.com/gpg \
        | gpg --dearmor --yes --output /usr/share/keyrings/hashicorp-archive-keyring.gpg \
    && printf '%s\n' \
        'deb [arch=amd64 signed-by=/usr/share/keyrings/hashicorp-archive-keyring.gpg] https://apt.releases.hashicorp.com noble main' \
        >/etc/apt/sources.list.d/hashicorp.list \
    && apt-get update \
    && apt-get install -y --no-install-recommends packer \
    && rm -rf /var/lib/apt/lists/*

RUN install -d -o "${VM_UID}" -g "${VM_GID}" -m 0700 \
        /home/vm/.cache \
        /home/vm/.config \
        /home/vm/examples/k8s-vm-runtime

COPY --chown=${VM_UID}:${VM_GID} library /home/vm/library
COPY vm /usr/local/bin/vm
COPY vm-as-owner /usr/local/bin/vm-as-owner
COPY entrypoint.sh /usr/local/bin/vm-k8s-supervisor
COPY nico-services.sh /usr/local/bin/nico-services

RUN chmod 0755 \
        /usr/local/bin/vm \
        /usr/local/bin/vm-as-owner \
        /usr/local/bin/vm-k8s-supervisor \
        /usr/local/bin/nico-services

ENV HOME=/home/vm
ENV XDG_CONFIG_HOME=/home/vm/.config
ENV XDG_RUNTIME_DIR=/run/vm-runtime

ENTRYPOINT ["/usr/local/bin/vm-k8s-supervisor"]
