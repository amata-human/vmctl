// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package pairing

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"golang.org/x/sys/unix"
)

const vxlanIPv6Overhead = 70

type Store interface {
	Dir() string
	NetworkPairForNetwork(context.Context, string) (domain.NetworkPair, error)
	NetworkPair(context.Context, string) (domain.NetworkPair, error)
	ListNetworkPairs(context.Context) ([]domain.NetworkPair, error)
	AddNetworkPair(context.Context, domain.NetworkPair) error
	UpdateNetworkPair(context.Context, domain.NetworkPair) error
	RemoveNetworkPair(context.Context, string) error
}

type PairingService struct {
	Store         Store
	Keys          KeyGenerator
	EndpointCheck EndpointAvailabilityChecker
	Runtime       Runtime
	NewID         func() (string, error)
	Now           func() time.Time

	ReconcileTimeout time.Duration
	ObserveTimeout   time.Duration
}

func NewService(store Store, runtime Runtime, configs ...vmdconfig.VMDConfig) PairingService {
	config := vmdconfig.Default()
	if len(configs) > 0 && configs[0] != (vmdconfig.VMDConfig{}) {
		config = configs[0]
	}
	return PairingService{
		Store: store, Runtime: runtime,
		ReconcileTimeout: config.ReconciliationTimeout, ObserveTimeout: config.RuntimeObservationTimeout,
	}
}

type OfferOptions struct {
	Endpoint   string
	ListenPort int
	MTU        int
}

type AcceptOptions struct {
	Endpoint            string
	ListenPort          int
	PersistentKeepalive int
}

func (s PairingService) Offer(ctx context.Context, network domain.Network, options OfferOptions) (domain.NetworkPair, Offer, error) {
	change, err := s.prepareOffer(ctx, network, options)
	if err != nil {
		return domain.NetworkPair{}, Offer{}, err
	}
	return s.executeOffer(ctx, change)
}

func (s PairingService) Accept(ctx context.Context, network domain.Network, offer Offer, options AcceptOptions) (domain.NetworkPair, Response, error) {
	change, err := s.prepareAccept(ctx, network, offer, options)
	if err != nil {
		return domain.NetworkPair{}, Response{}, err
	}
	return s.executeAccept(ctx, change)
}

func (s PairingService) materializePair(ctx context.Context, pair domain.NetworkPair) (domain.NetworkPair, error) {
	keys := s.Keys
	if keys == nil {
		keys = X25519KeyGenerator{}
	}
	keyPair, err := keys.Generate()
	if err != nil {
		return domain.NetworkPair{}, err
	}
	keyPath, err := action.DoValue(ctx, "write network pair private key", func() (string, error) {
		return writePrivateKey(ctx, s.Store.Dir(), pair.ID, keyPair.Private)
	})
	if err != nil {
		if keyPath != "" {
			cleanupErr := action.Do(context.WithoutCancel(ctx), "remove unacknowledged network pair private key", func() error {
				return removePrivateKey(s.Store.Dir(), pair.ID, keyPath)
			})
			err = diagnostic.WithRelated(err, cleanupErr)
		}
		return domain.NetworkPair{}, err
	}
	now := s.now()
	pair.PrivateKeyPath = keyPath
	pair.PublicKey = keyPair.Public
	pair.CreatedAt = now
	pair.UpdatedAt = now
	return pair, nil
}

func (s PairingService) cleanupUnregisteredPair(ctx context.Context, pair domain.NetworkPair, cause error) error {
	cleanupErr := action.Do(context.WithoutCancel(ctx), "remove unregistered network pair private key", func() error {
		return removePrivateKey(s.Store.Dir(), pair.ID, pair.PrivateKeyPath)
	})
	if cleanupErr != nil {
		return pairRegistrationCompensationError(pair.ID, cause, cleanupErr)
	}
	return cause
}

func (s PairingService) Complete(ctx context.Context, network domain.Network, response Response) (domain.NetworkPair, error) {
	change, err := s.prepareComplete(ctx, network, response)
	if err != nil {
		return domain.NetworkPair{}, err
	}
	return s.executeComplete(ctx, change)
}

func (s PairingService) Cancel(ctx context.Context, pair domain.NetworkPair) error {
	change, err := s.prepareCancel(ctx, pair.ID)
	if err != nil {
		return err
	}
	return s.executeCancel(ctx, change)
}

func (s PairingService) cancel(ctx context.Context, pair domain.NetworkPair) error {
	if pair.ExchangeState != domain.PairOfferPending {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "configured network pair cannot be cancelled", Fields: []diagnostic.Field{{Label: "pair", Value: pair.ID}, {Label: "exchange state", Value: string(pair.ExchangeState)}}, Hint: "use 'sudo vm network pair remove <pair>' to remove a configured pair"}
	}
	if err := action.Do(ctx, "remove canceled network pair private key", func() error {
		return removePrivateKey(s.Store.Dir(), pair.ID, pair.PrivateKeyPath)
	}); err != nil {
		return err
	}
	return s.Store.RemoveNetworkPair(ctx, pair.ID)
}

func (s PairingService) Remove(ctx context.Context, pair domain.NetworkPair) error {
	change, err := s.prepareRemove(ctx, pair.ID)
	if err != nil {
		return err
	}
	return s.executeRemove(ctx, change)
}

func (s PairingService) remove(ctx context.Context, pair domain.NetworkPair) error {
	if err := action.Do(ctx, "remove network pair private key", func() error {
		return removePrivateKey(s.Store.Dir(), pair.ID, pair.PrivateKeyPath)
	}); err != nil {
		return err
	}
	return s.Store.RemoveNetworkPair(ctx, pair.ID)
}

func (s PairingService) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s PairingService) ensureAddressesAvailable(ctx context.Context, pairID, local, remote string) error {
	pairs, err := s.Store.ListNetworkPairs(ctx)
	if err != nil {
		return err
	}
	for _, pair := range pairs {
		if pair.ID == pairID {
			continue
		}
		if pair.LocalAddress == local || pair.LocalAddress == remote || pair.RemoteAddress == local || pair.RemoteAddress == remote {
			return fmt.Errorf("pair-private address collision with pair %s", pair.ID)
		}
	}
	return nil
}

func (s PairingService) ensureVNIAvailable(ctx context.Context, pairID string, vni int) error {
	pairs, err := s.Store.ListNetworkPairs(ctx)
	if err != nil {
		return err
	}
	for _, pair := range pairs {
		if pair.ID == pairID {
			continue
		}
		for _, segment := range pair.Segments {
			if segment.VNI == vni {
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "derived VXLAN identifier is already in use", Fields: []diagnostic.Field{{Label: "conflicting pair", Value: pair.ID}, {Label: "VNI", Value: strconv.Itoa(vni)}}, Hint: "cancel this offer and create another one to derive a different VNI"}
			}
		}
	}
	return nil
}

func offerFromPair(pair domain.NetworkPair) (Offer, error) {
	if pair.ProtocolVersion != 2 || len(pair.Segments) != 1 || pair.LocalNetworkID == "" {
		return Offer{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "legacy stack pair cannot be resumed as a network pair", Fields: []diagnostic.Field{{Label: "pair", Value: pair.ID}}, Hint: "remove the legacy pair on both hosts, then create a new network pair"}
	}
	segment := pair.Segments[0]
	return Offer{PairID: pair.ID,
		Network:   NetworkIdentity{ID: pair.LocalNetworkID, Name: segment.NetworkName, MTU: segment.MTU},
		PublicKey: pair.PublicKey, Endpoint: pair.AdvertisedEndpoint, ListenPort: pair.ListenPort,
		WireGuardMTU: pair.WireGuardMTU,
		Segment:      Segment{ID: segment.SegmentID, VNI: segment.VNI, MTU: segment.MTU, Port: segment.Port}}, nil
}

func networkIdentity(network domain.Network) NetworkIdentity {
	return NetworkIdentity{ID: network.ID, Name: network.Name, MTU: network.MTU}
}

func networkAlreadyPaired(network, pairID string) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network already belongs to a pair", Fields: []diagnostic.Field{{Label: "network", Value: network}, {Label: "network pair", Value: pairID}}, Hint: "remove the existing pair before pairing this network again"}
}

func pairVNI(pairID string) int {
	digest := sha256.Sum256([]byte("vni:" + pairID))
	vni := int(digest[0])<<16 | int(digest[1])<<8 | int(digest[2])
	if vni == 0 {
		return 1
	}
	return vni
}

func pairAddresses(pairID string, role domain.PairRole) (string, string) {
	digest := sha256.Sum256([]byte(pairID))
	bytes := digest[:14]
	bytes[13] &= 0xfe
	address := fmt.Sprintf("fd6d:%02x%02x:%02x%02x:%02x%02x:%02x%02x:%02x%02x:%02x%02x:%02x%02x",
		bytes[0], bytes[1], bytes[2], bytes[3], bytes[4], bytes[5], bytes[6], bytes[7],
		bytes[8], bytes[9], bytes[10], bytes[11], bytes[12], bytes[13])
	base := netip.MustParseAddr(address)
	offerer, responder := base.String()+"/127", base.Next().String()+"/127"
	if role == domain.PairResponder {
		return responder, offerer
	}
	return offerer, responder
}

func interfaceName(pairID string) string {
	return "vmp" + strings.ReplaceAll(pairID, "-", "")[:8]
}

func writePrivateKey(ctx context.Context, stateDir, pairID, key string) (string, error) {
	if stateDir == "" {
		return "", errors.New("state directory is empty")
	}
	pairRoot := filepath.Join(stateDir, "pairs")
	if err := secureDirectory(pairRoot); err != nil {
		return "", fmt.Errorf("create pair key directory: %w", err)
	}
	directory := filepath.Join(pairRoot, pairID)
	if err := secureDirectory(directory); err != nil {
		return "", fmt.Errorf("create pair key directory: %w", err)
	}
	path := filepath.Join(directory, "private.key")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- path is fixed beneath the secured pair state directory
	if err != nil {
		return "", fmt.Errorf("create pair private key: %w", err)
	}
	if _, err = file.WriteString(key + "\n"); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); closeErr != nil {
		if err == nil {
			err = closeErr
		} else {
			err = diagnostic.WithRelated(err, closeErr)
		}
	}
	if err != nil {
		primary := fmt.Errorf("write pair private key: %w", err)
		cleanupErr := action.Do(context.WithoutCancel(ctx), "remove incomplete network pair private key", func() error {
			return removePrivateKey(stateDir, pairID, path)
		})
		return "", diagnostic.WithRelated(primary, cleanupErr)
	}
	if err := restoreArtifactOwner(pairRoot, directory, path); err != nil {
		cleanupErr := action.Do(context.WithoutCancel(ctx), "remove incomplete network pair private key", func() error {
			return removePrivateKey(stateDir, pairID, path)
		})
		return "", diagnostic.WithRelated(err, cleanupErr)
	}
	return path, nil
}

func secureDirectory(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refuse non-directory pair state path %s", path)
	}
	return os.Chmod(path, 0o700) // #nosec G302 -- directories require execute permission and 0700 is owner-only
}

func restoreArtifactOwner(paths ...string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	uid, uidErr := strconv.Atoi(os.Getenv("SUDO_UID"))
	gid, gidErr := strconv.Atoi(os.Getenv("SUDO_GID"))
	if uidErr != nil || gidErr != nil || uid <= 0 || gid < 0 {
		return nil
	}
	for _, path := range paths {
		if err := os.Chown(path, uid, gid); err != nil {
			return fmt.Errorf("restore pair key ownership: %w", err)
		}
	}
	return nil
}

func removePrivateKey(stateDir, pairID, savedPath string) (returnErr error) {
	expectedPath, err := validatePrivateKeyPath(stateDir, pairID, savedPath)
	if err != nil {
		return err
	}
	stateDirectory, err := openPairStateDirectory(stateDir, pairID)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := closePairArtifactDirectory(stateDirectory, stateDir, pairID); closeErr != nil {
			returnErr = retainPairArtifactCleanup(returnErr, closeErr)
		}
	}()
	pairsPath := filepath.Join(stateDir, "pairs")
	pairsDirectory, found, err := openPairArtifactDirectoryAt(stateDirectory, "pairs", pairsPath, pairID)
	if err != nil || !found {
		return err
	}
	defer func() {
		if closeErr := closePairArtifactDirectory(pairsDirectory, pairsPath, pairID); closeErr != nil {
			returnErr = retainPairArtifactCleanup(returnErr, closeErr)
		}
	}()
	pairPath := filepath.Dir(expectedPath)
	pairDirectory, found, err := openPairArtifactDirectoryAt(pairsDirectory, pairID, pairPath, pairID)
	if err != nil || !found {
		return err
	}
	defer func() {
		if closeErr := closePairArtifactDirectory(pairDirectory, pairPath, pairID); closeErr != nil {
			returnErr = retainPairArtifactCleanup(returnErr, closeErr)
		}
	}()

	foundType, exists, err := pairArtifactTypeAt(int(pairDirectory.Fd()), "private.key")
	if err != nil {
		return pairArtifactAccessError("network pair private key cannot be inspected", pairID, expectedPath, err)
	}
	if exists && foundType != "regular file" {
		return &diagnostic.Error{
			Code: diagnostic.CodeCorrupt, Summary: "network pair private key path is unsafe",
			Fields: []diagnostic.Field{{Label: "pair", Value: pairID}, {Label: "expected path", Value: expectedPath}, {Label: "expected type", Value: "regular file"}, {Label: "found", Value: foundType}},
			Hint:   "inspect the saved network pair before retrying removal",
		}
	}
	if exists {
		if err := unix.Unlinkat(int(pairDirectory.Fd()), "private.key", 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return pairArtifactAccessError("network pair private key cannot be removed", pairID, expectedPath, err)
		}
	}
	if err := unix.Unlinkat(int(pairsDirectory.Fd()), pairID, unix.AT_REMOVEDIR); err != nil &&
		!errors.Is(err, unix.ENOENT) && !errors.Is(err, unix.ENOTEMPTY) && !errors.Is(err, unix.EEXIST) {
		return pairArtifactAccessError("network pair private key directory cannot be removed", pairID, pairPath, err)
	}
	return nil
}

func validatePrivateKeyPath(stateDir, pairID, savedPath string) (string, error) {
	if stateDir == "" || !filepath.IsAbs(stateDir) || filepath.Clean(stateDir) != stateDir {
		return "", &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "network pair state directory is invalid",
			Fields: []diagnostic.Field{{Label: "received path", Value: stateDir}, {Label: "expected", Value: "a clean absolute state directory"}},
		}
	}
	if !singlePairPathComponent(pairID) {
		return "", &diagnostic.Error{
			Code: diagnostic.CodeCorrupt, Summary: "network pair identity is unsafe",
			Fields: []diagnostic.Field{{Label: "pair", Value: pairID}, {Label: "expected", Value: "a single path component"}},
			Hint:   "inspect the saved network pair before retrying removal",
		}
	}
	expectedPath := filepath.Join(stateDir, "pairs", pairID, "private.key")
	if savedPath != expectedPath {
		return "", &diagnostic.Error{
			Code: diagnostic.CodeCorrupt, Summary: "network pair private key path is invalid",
			Fields: []diagnostic.Field{{Label: "pair", Value: pairID}, {Label: "saved path", Value: savedPath}, {Label: "expected path", Value: expectedPath}},
			Hint:   "inspect the saved network pair and repair its private-key path before retrying removal",
		}
	}
	return expectedPath, nil
}

func singlePairPathComponent(value string) bool {
	return value != "" && value != "." && value != ".." && filepath.Base(value) == value &&
		!strings.ContainsRune(value, filepath.Separator) && !strings.ContainsRune(value, 0)
}

func openPairStateDirectory(path, pairID string) (*os.File, error) {
	fd, err := unix.Open(string(filepath.Separator), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, pairArtifactAccessError("network pair state directory cannot be opened", pairID, path, err)
	}
	currentPath := string(filepath.Separator)
	components := strings.Split(strings.TrimPrefix(path, string(filepath.Separator)), string(filepath.Separator))
	for _, component := range components {
		if component == "" {
			continue
		}
		componentPath := filepath.Join(currentPath, component)
		next, openErr := unix.Openat(fd, component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if openErr != nil {
			primary := pairArtifactAccessError("network pair state directory cannot be opened", pairID, componentPath, openErr)
			return nil, diagnostic.WithRelated(primary, unix.Close(fd))
		}
		if closeErr := unix.Close(fd); closeErr != nil {
			primary := pairArtifactAccessError("network pair state directory cannot be closed", pairID, currentPath, closeErr)
			return nil, diagnostic.WithRelated(primary, unix.Close(next))
		}
		fd = next
		currentPath = componentPath
	}
	return os.NewFile(uintptr(fd), path), nil
}

func openPairArtifactDirectoryAt(parent *os.File, name, path, pairID string) (*os.File, bool, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, pairArtifactAccessError("network pair private key directory cannot be opened", pairID, path, err)
	}
	return os.NewFile(uintptr(fd), path), true, nil
}

func closePairArtifactDirectory(directory *os.File, path, pairID string) error {
	if err := directory.Close(); err != nil {
		return pairArtifactAccessError("network pair private key directory cannot be closed", pairID, path, err)
	}
	return nil
}

func pairArtifactTypeAt(directoryFD int, name string) (string, bool, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(directoryFD, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return "", false, nil
		}
		return "", false, err
	}
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		return "directory", true, nil
	case unix.S_IFREG:
		return "regular file", true, nil
	case unix.S_IFLNK:
		return "symbolic link", true, nil
	default:
		return "special file", true, nil
	}
}

func pairArtifactAccessError(summary, pairID, path string, cause error) error {
	code := diagnostic.CodeUnavailable
	hint := "verify ownership and permissions for the state directory"
	if errors.Is(cause, os.ErrPermission) {
		code = diagnostic.CodePermission
	}
	if errors.Is(cause, unix.ELOOP) || errors.Is(cause, unix.ENOTDIR) {
		code = diagnostic.CodeCorrupt
		hint = "inspect the saved network pair before retrying removal"
	}
	return &diagnostic.Error{
		Code: code, Summary: summary,
		Fields: []diagnostic.Field{{Label: "pair", Value: pairID}, {Label: "expected path", Value: path}},
		Hint:   hint, Cause: cause,
	}
}

func retainPairArtifactCleanup(primary, cleanup error) error {
	if primary == nil {
		return cleanup
	}
	return diagnostic.WithRelated(primary, cleanup)
}
