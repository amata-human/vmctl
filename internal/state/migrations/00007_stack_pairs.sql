-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
CREATE TABLE stack_deployments (
    id TEXT PRIMARY KEY,
    stack_name TEXT NOT NULL,
    source_identity TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL
);
CREATE INDEX stack_deployments_name ON stack_deployments(stack_name, created_at, id);

CREATE TABLE stack_pairs (
    id TEXT PRIMARY KEY,
    local_deployment_id TEXT NOT NULL REFERENCES stack_deployments(id),
    remote_deployment_id TEXT,
    role TEXT NOT NULL CHECK (role IN ('offerer', 'responder')),
    private_key_path TEXT NOT NULL,
    public_key TEXT NOT NULL,
    remote_public_key TEXT,
    local_address TEXT NOT NULL,
    remote_address TEXT NOT NULL,
    listen_port INTEGER NOT NULL,
    advertised_endpoint TEXT,
    remote_endpoint TEXT,
    persistent_keepalive INTEGER NOT NULL DEFAULT 0,
    wireguard_mtu INTEGER NOT NULL,
    interface_name TEXT NOT NULL UNIQUE,
    namespace_pid INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL CHECK (state IN ('pending', 'paired')),
    operation_state TEXT NOT NULL CHECK (operation_state IN ('ready', 'applying')),
    offer_digest TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(local_deployment_id)
);
CREATE INDEX stack_pairs_created_at ON stack_pairs(created_at, id);

CREATE TABLE stack_pair_segments (
    pair_id TEXT NOT NULL REFERENCES stack_pairs(id) ON DELETE CASCADE,
    network_name TEXT NOT NULL,
    segment_id TEXT NOT NULL,
    vni INTEGER NOT NULL,
    udp_port INTEGER NOT NULL,
    mtu INTEGER NOT NULL,
    PRIMARY KEY(pair_id, segment_id),
    UNIQUE(pair_id, vni)
);

-- +goose Down
DROP TABLE stack_pair_segments;
DROP TABLE stack_pairs;
DROP TABLE stack_deployments;
