-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE stack_pair_segments RENAME TO legacy_stack_pair_segments;
ALTER TABLE stack_pairs RENAME TO legacy_stack_pairs;

CREATE TABLE network_pairs (
    id TEXT PRIMARY KEY,
    protocol_version INTEGER NOT NULL CHECK (protocol_version IN (1, 2)),
    local_network_id TEXT REFERENCES networks(id),
    remote_network_id TEXT,
    remote_network_name TEXT NOT NULL DEFAULT '',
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
    exchange_state TEXT NOT NULL CHECK (exchange_state IN ('offer-pending', 'configured')),
    apply_state TEXT NOT NULL CHECK (apply_state IN ('not-applied', 'applying', 'applied')),
    offer_digest TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(local_network_id)
);

INSERT INTO network_pairs (
    id, protocol_version, local_network_id, role, private_key_path, public_key,
    remote_public_key, local_address, remote_address, listen_port,
    advertised_endpoint, remote_endpoint, persistent_keepalive, wireguard_mtu,
    interface_name, namespace_pid, exchange_state, apply_state, offer_digest,
    created_at, updated_at
)
SELECT
    pair.id, 1,
    CASE WHEN (SELECT COUNT(*) FROM legacy_stack_pair_segments segment WHERE segment.pair_id = pair.id) = 1
         THEN (SELECT network.id
               FROM legacy_stack_pair_segments segment
               JOIN networks network ON network.name = segment.network_name
               WHERE segment.pair_id = pair.id
               LIMIT 1)
         ELSE NULL END,
    pair.role, pair.private_key_path, pair.public_key,
    pair.remote_public_key, pair.local_address, pair.remote_address,
    pair.listen_port, pair.advertised_endpoint, pair.remote_endpoint,
    pair.persistent_keepalive, pair.wireguard_mtu, pair.interface_name,
    pair.namespace_pid,
    CASE pair.state WHEN 'paired' THEN 'configured' ELSE 'offer-pending' END,
    CASE pair.operation_state WHEN 'applying' THEN 'applying' ELSE 'applied' END,
    pair.offer_digest, pair.created_at, pair.updated_at
FROM legacy_stack_pairs pair;

CREATE INDEX network_pairs_created_at ON network_pairs(created_at, id);

CREATE TABLE network_pair_segments (
    pair_id TEXT NOT NULL REFERENCES network_pairs(id) ON DELETE CASCADE,
    network_id TEXT REFERENCES networks(id),
    network_name TEXT NOT NULL,
    segment_id TEXT NOT NULL,
    vni INTEGER NOT NULL,
    udp_port INTEGER NOT NULL,
    mtu INTEGER NOT NULL,
    PRIMARY KEY(pair_id, segment_id),
    UNIQUE(pair_id, vni)
);

INSERT INTO network_pair_segments (
    pair_id, network_id, network_name, segment_id, vni, udp_port, mtu
)
SELECT segment.pair_id, network.id, segment.network_name, segment.segment_id,
       segment.vni, segment.udp_port, segment.mtu
FROM legacy_stack_pair_segments segment
LEFT JOIN networks network ON network.name = segment.network_name;

DROP TABLE legacy_stack_pair_segments;
DROP TABLE legacy_stack_pairs;
DROP TABLE stack_deployments;

-- +goose Down
CREATE TABLE stack_deployments (
    id TEXT PRIMARY KEY,
    stack_name TEXT NOT NULL,
    source_identity TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL
);
CREATE INDEX stack_deployments_name ON stack_deployments(stack_name, created_at, id);

CREATE TABLE stack_pairs (
    id TEXT PRIMARY KEY,
    local_deployment_id TEXT REFERENCES stack_deployments(id),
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
    updated_at TEXT NOT NULL
);

INSERT INTO stack_pairs (
    id, role, private_key_path, public_key, remote_public_key, local_address,
    remote_address, listen_port, advertised_endpoint, remote_endpoint,
    persistent_keepalive, wireguard_mtu, interface_name, namespace_pid, state,
    operation_state, offer_digest, created_at, updated_at
)
SELECT id, role, private_key_path, public_key, remote_public_key, local_address,
       remote_address, listen_port, advertised_endpoint, remote_endpoint,
       persistent_keepalive, wireguard_mtu, interface_name, namespace_pid,
       CASE exchange_state WHEN 'configured' THEN 'paired' ELSE 'pending' END,
       CASE apply_state WHEN 'applying' THEN 'applying' ELSE 'ready' END,
       offer_digest, created_at, updated_at
FROM network_pairs;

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

INSERT INTO stack_pair_segments (pair_id, network_name, segment_id, vni, udp_port, mtu)
SELECT pair_id, network_name, segment_id, vni, udp_port, mtu
FROM network_pair_segments;

DROP TABLE network_pair_segments;
DROP TABLE network_pairs;
