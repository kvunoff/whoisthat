package xraymgr

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"whoisthat-core/lib/logger"
	"whoisthat-core/lib/netmark"
	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

// systemXrayCandidates are the standard root-owned system locations. PATH and
// relative/current-directory paths are deliberately not searched here.
var systemXrayCandidates = []string{"/usr/local/bin/xray", "/usr/bin/xray"}

type Manager struct {
	mu            sync.RWMutex
	status        structs.XrayStatusInfo
	binPath       string
	onProgress    func(structs.XrayStatusInfo)
	isDownloading bool
	httpClient    *http.Client
}

var (
	defaultManager *Manager
	once           sync.Once
)

// GetManager returns the singleton Xray runtime manager instance.
func GetManager() *Manager {
	once.Do(func() {
		defaultManager = NewManager()
	})
	return defaultManager
}

// NewManager creates a new instance of Xray manager.
func NewManager() *Manager {
	return &Manager{
		status: structs.XrayStatusInfo{
			TargetVersion: PinnedVersion,
			Status:        "missing",
			Progress:      0,
		},
		httpClient: &http.Client{
			Timeout:   120 * time.Second,
			Transport: netmark.Transport(),
		},
	}
}

// SetProgressCallback registers a callback for live status and progress updates.
func (m *Manager) SetProgressCallback(fn func(structs.XrayStatusInfo)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onProgress = fn
}

func (m *Manager) notify(st structs.XrayStatusInfo) {
	m.mu.RLock()
	cb := m.onProgress
	m.mu.RUnlock()
	if cb != nil {
		cb(st)
	}
}

// GetStatus returns the current Xray status info.
func (m *Manager) GetStatus() structs.XrayStatusInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

// GetXrayBin returns the path to the verified Xray binary if ready.
func (m *Manager) GetXrayBin() (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.status.Status == "ready" && m.binPath != "" {
		return m.binPath, nil
	}
	if m.status.Status == "downloading" {
		return "", fmt.Errorf("Xray-core %s is downloading (%d%%)", PinnedVersion, m.status.Progress)
	}
	return "", fmt.Errorf("Xray-core %s is not ready (status: %s)", PinnedVersion, m.status.Status)
}

// RuntimeDir returns the directory path for the pinned Xray version.
func RuntimeDir() (string, error) {
	return filepath.Join(utils.DataDir(), "runtimes", "xray", PinnedVersion), nil
}

func parseVersionParts(v string) ([]int, bool) {
	v = strings.TrimPrefix(v, "v")
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, false
		}
		out = append(out, n)
	}
	return out, len(out) > 0
}

func compareVersions(a, b string) int {
	pa, oka := parseVersionParts(a)
	pb, okb := parseVersionParts(b)
	if !oka || !okb {
		return strings.Compare(a, b)
	}
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// cleanupOldRuntimesIn keeps the current runtime and the newest other
// version (rollback target for a still-running old core), and removes
// every older version directory. Non-version entries are left alone.
func cleanupOldRuntimesIn(base, current string) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	var versions []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, ok := parseVersionParts(e.Name()); ok {
			versions = append(versions, e.Name())
		}
	}
	sort.Slice(versions, func(i, j int) bool { return compareVersions(versions[i], versions[j]) > 0 })
	keep := map[string]bool{current: true}
	for _, v := range versions {
		if v == current {
			continue
		}
		keep[v] = true // newest non-current version
		break
	}
	for _, v := range versions {
		if keep[v] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(base, v)); err != nil {
			logger.Warnf("xraymgr: could not remove old runtime %s: %v", v, err)
		} else {
			logger.Infof("xraymgr: removed old runtime %s", v)
		}
	}
}

func cleanupOldRuntimes() {
	runtimeDir, err := RuntimeDir()
	if err != nil {
		return
	}
	cleanupOldRuntimesIn(filepath.Dir(runtimeDir), PinnedVersion)
}

// VerifiedManagedBinaryPath returns the managed binary path only when it is a
// regular non-symlink file whose digest matches xray.sha256. It never executes
// the binary.
func VerifiedManagedBinaryPath() (string, error) {
	runtimeDir, err := RuntimeDir()
	if err != nil {
		return "", err
	}
	managedBin := filepath.Join(runtimeDir, "xray")
	info, err := os.Lstat(managedBin)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fmt.Errorf("managed xray %s is not a regular file", managedBin)
	}
	if err := verifyDigest(runtimeDir, managedBin); err != nil {
		return "", err
	}
	return managedBin, nil
}

// Init inspects existing managed runtimes and system binaries to resolve the pinned Xray binary.
func (m *Manager) Init() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.status.TargetVersion = PinnedVersion

	runtimeDir, err := RuntimeDir()
	if err == nil {
		managedBin := filepath.Join(runtimeDir, "xray")
		// Verify the digest before executing anything, even the managed copy.
		if bin, digestErr := VerifiedManagedBinaryPath(); digestErr == nil {
			if matches, ver, err := CheckBinaryVersion(bin, PinnedVersion); err == nil && matches {
				m.binPath = bin
				m.status.Status = "ready"
				m.status.Version = ver
				m.status.Progress = 100
				logger.Infof("xraymgr: managed Xray %s verified ready at %s", ver, bin)
				cleanupOldRuntimes()
				return nil
			} else {
				logger.Warnf("xraymgr: existing managed binary %s did not pass version check: matches=%v, ver=%s, err=%v", managedBin, matches, ver, err)
			}
		} else if _, statErr := os.Lstat(managedBin); statErr == nil {
			logger.Warnf("xraymgr: managed binary %s failed the integrity check: %v", managedBin, digestErr)
		}
	}

	// Fallback: adopt a validated system binary, copy it into the managed
	// runtime, then verify the copy's version. An unvalidated candidate is
	// never executed, and a failed copy/digest check never falls back to
	// executing the system path directly.
	for _, sysPath := range utils.RemoveDuplicates(systemXrayCandidates) {
		srcFile, resolved, err := openValidatedSystemBinary(sysPath)
		if err != nil {
			if _, statErr := os.Lstat(sysPath); statErr == nil {
				logger.Warnf("xraymgr: ignoring invalid system xray at %s: %v", sysPath, err)
			}
			continue
		}
		logger.Infof("xraymgr: validating system xray from %s", resolved)
		adoptErr := m.adoptSystemBinaryFile(srcFile, runtimeDir)
		srcFile.Close()
		if adoptErr != nil {
			logger.Warnf("xraymgr: cannot adopt system xray at %s: %v", resolved, adoptErr)
			continue
		}
		managedBin := filepath.Join(runtimeDir, "xray")
		matches, ver, err := CheckBinaryVersion(managedBin, PinnedVersion)
		if err == nil && matches {
			m.binPath = managedBin
			m.status.Status = "ready"
			m.status.Version = ver
			m.status.Progress = 100
			logger.Infof("xraymgr: adopted system Xray %s into %s", ver, managedBin)
			cleanupOldRuntimes()
			return nil
		}
		logger.Warnf("xraymgr: adopted system xray did not match pinned %s: matches=%v, ver=%s, err=%v", PinnedVersion, matches, ver, err)
		_ = os.Remove(managedBin)
		_ = os.Remove(filepath.Join(runtimeDir, digestName))
	}

	m.status.Status = "missing"
	m.status.Progress = 0
	return nil
}

// adoptSystemBinaryFile copies an already validated open descriptor into the
// managed runtime directory and records its digest.
func (m *Manager) adoptSystemBinaryFile(srcFile *os.File, destDir string) error {
	if _, err := srcFile.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return err
	}
	destPath := filepath.Join(destDir, "xray")

	destFile, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(destFile, srcFile); err != nil {
		destFile.Close()
		return err
	}
	if err := destFile.Close(); err != nil {
		return err
	}
	if err := os.Chmod(destPath, 0755); err != nil {
		return err
	}
	return writeDigest(destDir, destPath)
}

// EnsureRuntimeAsync starts a background download if the binary is missing or not ready.
func (m *Manager) EnsureRuntimeAsync() {
	m.mu.Lock()
	if m.status.Status == "ready" || m.isDownloading {
		m.mu.Unlock()
		return
	}
	m.isDownloading = true
	m.status.Status = "downloading"
	m.status.Progress = 0
	m.status.Error = ""
	stCopy := m.status
	m.mu.Unlock()

	m.notify(stCopy)

	go func() {
		err := m.downloadAndInstall()
		m.mu.Lock()
		m.isDownloading = false
		if err != nil {
			m.status.Status = "error"
			m.status.Error = err.Error()
			logger.Errorf("xraymgr: download and installation failed: %v", err)
		} else {
			m.status.Status = "ready"
			m.status.Version = PinnedVersion
			m.status.Progress = 100
			m.status.Error = ""
			logger.Infof("xraymgr: Xray %s ready at %s", PinnedVersion, m.binPath)
		}
		st := m.status
		m.mu.Unlock()
		m.notify(st)
	}()
}

// downloadAndInstall performs the complete download, verification and installation flow.
func (m *Manager) downloadAndInstall() error {
	arch, err := GetTargetArch()
	if err != nil {
		return err
	}

	runtimeDir, err := RuntimeDir()
	if err != nil {
		return err
	}
	baseDir := filepath.Dir(runtimeDir)
	if err := os.MkdirAll(baseDir, 0755); err != nil {
		return fmt.Errorf("failed to create runtimes directory: %w", err)
	}

	tempDir := filepath.Join(baseDir, fmt.Sprintf("%s.tmp-%d", PinnedVersion, time.Now().UnixNano()))
	if err := os.MkdirAll(tempDir, 0755); err != nil {
		return fmt.Errorf("failed to create temporary directory: %w", err)
	}
	defer os.RemoveAll(tempDir)

	zipDest := filepath.Join(tempDir, "xray.zip")

	// 1. Fetch expected digest. Fail closed: an archive without a verified
	// checksum must never be installed.
	expectedSHA, err := fetchDigest(m.httpClient, PinnedVersion, arch)
	if err != nil {
		return fmt.Errorf("failed to fetch Xray checksum: %w", err)
	}

	// 2. Download zip with progress reporting
	err = downloadArchive(m.httpClient, PinnedVersion, arch, zipDest, func(current, total int64) {
		m.mu.Lock()
		m.status.BytesDownloaded = current
		m.status.TotalBytes = total
		if total > 0 {
			m.status.Progress = int((current * 100) / total)
		}
		st := m.status
		m.mu.Unlock()
		m.notify(st)
	})
	if err != nil {
		return fmt.Errorf("failed to download Xray archive: %w", err)
	}

	// 3. Verify SHA256
	if err := verifySHA256(zipDest, expectedSHA); err != nil {
		return fmt.Errorf("checksum verification failed: %w", err)
	}
	logger.Infof("xraymgr: checksum verified OK: %s", expectedSHA)

	// 4. Extract archive
	extractedDir := filepath.Join(tempDir, "extracted")
	if err := unzipArchive(zipDest, extractedDir); err != nil {
		return fmt.Errorf("failed to extract Xray archive: %w", err)
	}

	testBin := filepath.Join(extractedDir, "xray")
	if _, err := os.Stat(testBin); err != nil {
		return fmt.Errorf("extracted archive did not contain xray binary: %w", err)
	}
	utils.EnsurePerms(testBin, 0755)

	// 5. Test run the extracted binary
	matches, actualVer, err := CheckBinaryVersion(testBin, PinnedVersion)
	if err != nil {
		return fmt.Errorf("downloaded binary failed verification: %w", err)
	}
	if !matches {
		return fmt.Errorf("downloaded binary version %q did not match pinned version %q", actualVer, PinnedVersion)
	}
	if err := writeDigest(extractedDir, testBin); err != nil {
		return fmt.Errorf("failed to record binary digest: %w", err)
	}

	// 6. Move to final runtime directory
	_ = os.RemoveAll(runtimeDir)
	if err := os.Rename(extractedDir, runtimeDir); err != nil {
		return fmt.Errorf("failed to move extracted runtime to %s: %w", runtimeDir, err)
	}

	finalBin := filepath.Join(runtimeDir, "xray")
	m.mu.Lock()
	m.binPath = finalBin
	m.mu.Unlock()
	cleanupOldRuntimes()

	return nil
}
