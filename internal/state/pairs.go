// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func (s *Store) ListNetworkPairs(ctx context.Context) ([]domain.NetworkPair, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]domain.NetworkPair, error) {
		return queryNetworkPairs(ctx, r, `SELECT `+networkPairColumns+` FROM network_pairs ORDER BY created_at, id`)
	})
}

func (s *Store) NetworkPair(ctx context.Context, target string) (domain.NetworkPair, error) {
	pairs, err := s.ListNetworkPairs(ctx)
	if err != nil {
		return domain.NetworkPair{}, err
	}
	candidates := make([]identifier.Candidate, 0, len(pairs))
	for _, pair := range pairs {
		candidates = append(candidates, identifier.Candidate{ID: pair.ID, Name: pair.LocalNetworkName()})
	}
	candidate, err := identifier.Resolve(target, candidates)
	if err != nil {
		return domain.NetworkPair{}, resourceLookupError("network pair", target, "ID", "network pair list", err)
	}
	for _, pair := range pairs {
		if pair.ID == candidate.ID {
			return pair, nil
		}
	}
	return domain.NetworkPair{}, resourceLookupError("network pair", target, "ID", "network pair list", identifier.ErrNotFound)
}

func (s *Store) NetworkPairForNetwork(ctx context.Context, networkID string) (domain.NetworkPair, error) {
	pairs, err := readStore(ctx, s, func(r sqlRunner) ([]domain.NetworkPair, error) {
		return queryNetworkPairs(ctx, r, `SELECT `+networkPairColumns+` FROM network_pairs WHERE local_network_id = ?`, networkID)
	})
	if err != nil {
		return domain.NetworkPair{}, err
	}
	if len(pairs) == 0 {
		return domain.NetworkPair{}, identifier.ErrNotFound
	}
	return pairs[0], nil
}

func (s *Store) AddNetworkPair(ctx context.Context, pair domain.NetworkPair) error {
	return s.write(ctx, "add network pair state", func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `INSERT INTO network_pairs
(id, protocol_version, local_network_id, remote_network_id, remote_network_name, role, private_key_path,
 public_key, remote_public_key, local_address, remote_address, listen_port,
 advertised_endpoint, remote_endpoint, persistent_keepalive, wireguard_mtu,
 interface_name, namespace_pid, exchange_state, apply_state, offer_digest,
 created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			pair.ID, pair.ProtocolVersion, nullable(pair.LocalNetworkID), nullable(pair.RemoteNetworkID), pair.RemoteNetworkName,
			string(pair.Role), pair.PrivateKeyPath, pair.PublicKey, nullable(pair.RemotePublicKey),
			pair.LocalAddress, pair.RemoteAddress, pair.ListenPort, nullable(pair.AdvertisedEndpoint),
			nullable(pair.RemoteEndpoint), pair.PersistentKeepalive, pair.WireGuardMTU,
			pair.InterfaceName, pair.NamespacePID, string(pair.ExchangeState), string(pair.ApplyState),
			pair.OfferDigest, formatTime(pair.CreatedAt), formatTime(pair.UpdatedAt))
		if err != nil {
			return fmt.Errorf("add network pair: %w", err)
		}
		return replacePairSegments(ctx, conn, pair.ID, pair.Segments)
	})
}

func (s *Store) UpdateNetworkPair(ctx context.Context, pair domain.NetworkPair) error {
	return s.write(ctx, "update network pair state", func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `UPDATE network_pairs SET
local_network_id = ?, remote_network_id = ?, remote_network_name = ?, remote_public_key = ?,
advertised_endpoint = ?, remote_endpoint = ?, persistent_keepalive = ?, listen_port = ?,
namespace_pid = ?, exchange_state = ?, apply_state = ?, updated_at = ? WHERE id = ?`,
			nullable(pair.LocalNetworkID), nullable(pair.RemoteNetworkID), pair.RemoteNetworkName,
			nullable(pair.RemotePublicKey), nullable(pair.AdvertisedEndpoint), nullable(pair.RemoteEndpoint),
			pair.PersistentKeepalive, pair.ListenPort, pair.NamespacePID, string(pair.ExchangeState),
			string(pair.ApplyState), formatTime(pair.UpdatedAt), pair.ID)
		if err != nil {
			return fmt.Errorf("update network pair: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rows != 1 {
			return identifier.ErrNotFound
		}
		return replacePairSegments(ctx, conn, pair.ID, pair.Segments)
	})
}

func (s *Store) RemoveNetworkPair(ctx context.Context, id string) error {
	return s.write(ctx, "remove network pair state", func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `DELETE FROM network_pairs WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("remove network pair: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rows != 1 {
			return identifier.ErrNotFound
		}
		return nil
	})
}

const networkPairColumns = `id, protocol_version, local_network_id, remote_network_id, remote_network_name,
role, private_key_path, public_key, remote_public_key, local_address, remote_address,
listen_port, advertised_endpoint, remote_endpoint, persistent_keepalive, wireguard_mtu,
interface_name, namespace_pid, exchange_state, apply_state, offer_digest, created_at, updated_at`

func queryNetworkPairs(ctx context.Context, r sqlRunner, query string, args ...any) ([]domain.NetworkPair, error) {
	rows, err := r.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query network pairs: %w", err)
	}
	var pairs []domain.NetworkPair
	for rows.Next() {
		pair, scanErr := scanNetworkPair(rows)
		if scanErr != nil {
			return nil, closeRows(scanErr, rows)
		}
		pairs = append(pairs, pair)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close network pairs: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read network pairs: %w", err)
	}
	for index := range pairs {
		segments, segmentErr := queryPairSegments(ctx, r, pairs[index].ID)
		if segmentErr != nil {
			return nil, segmentErr
		}
		pairs[index].Segments = segments
	}
	return pairs, nil
}

func scanNetworkPair(row scanner) (domain.NetworkPair, error) {
	var pair domain.NetworkPair
	var localNetwork, remoteNetwork, remoteKey, advertised, remoteEndpoint sql.NullString
	var role, exchangeState, applyState, created, updated string
	err := row.Scan(&pair.ID, &pair.ProtocolVersion, &localNetwork, &remoteNetwork, &pair.RemoteNetworkName,
		&role, &pair.PrivateKeyPath, &pair.PublicKey, &remoteKey, &pair.LocalAddress,
		&pair.RemoteAddress, &pair.ListenPort, &advertised, &remoteEndpoint,
		&pair.PersistentKeepalive, &pair.WireGuardMTU, &pair.InterfaceName,
		&pair.NamespacePID, &exchangeState, &applyState, &pair.OfferDigest, &created, &updated)
	if err != nil {
		return pair, stateDecodeError(fmt.Errorf("decode network pair: %w", err))
	}
	pair.LocalNetworkID, pair.RemoteNetworkID = localNetwork.String, remoteNetwork.String
	pair.RemotePublicKey = remoteKey.String
	pair.AdvertisedEndpoint, pair.RemoteEndpoint = advertised.String, remoteEndpoint.String
	pair.Role = domain.PairRole(role)
	pair.ExchangeState = domain.PairExchangeState(exchangeState)
	pair.ApplyState = domain.PairApplyState(applyState)
	pair.CreatedAt, err = parseTime(created)
	if err == nil {
		pair.UpdatedAt, err = parseTime(updated)
	}
	if err != nil {
		return pair, stateDecodeError(fmt.Errorf("decode network pair time: %w", err))
	}
	return pair, nil
}

func queryPairSegments(ctx context.Context, r sqlRunner, pairID string) ([]domain.PairSegment, error) {
	rows, err := r.QueryContext(ctx, `SELECT pair_id, network_id, network_name,
segment_id, vni, udp_port, mtu FROM network_pair_segments WHERE pair_id = ? ORDER BY segment_id`, pairID)
	if err != nil {
		return nil, err
	}
	var segments []domain.PairSegment
	for rows.Next() {
		var segment domain.PairSegment
		var networkID sql.NullString
		if err := rows.Scan(&segment.PairID, &networkID, &segment.NetworkName, &segment.SegmentID,
			&segment.VNI, &segment.Port, &segment.MTU); err != nil {
			return nil, closeRows(err, rows)
		}
		segment.NetworkID = networkID.String
		segments = append(segments, segment)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close network pair segments: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read network pair segments: %w", err)
	}
	return segments, nil
}

func replacePairSegments(ctx context.Context, r sqlRunner, pairID string, segments []domain.PairSegment) error {
	if _, err := r.ExecContext(ctx, `DELETE FROM network_pair_segments WHERE pair_id = ?`, pairID); err != nil {
		return err
	}
	for _, segment := range segments {
		_, err := r.ExecContext(ctx, `INSERT INTO network_pair_segments
(pair_id, network_id, network_name, segment_id, vni, udp_port, mtu) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			pairID, nullable(segment.NetworkID), segment.NetworkName, segment.SegmentID,
			segment.VNI, segment.Port, segment.MTU)
		if err != nil {
			return err
		}
	}
	return nil
}

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}
