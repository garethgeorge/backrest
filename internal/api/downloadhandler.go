package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator"
	"go.uber.org/zap"
)

func NewDownloadHandler(oplog *oplog.OpLog, orchestrator *orchestrator.Orchestrator) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenStr := strings.TrimSuffix(r.URL.Path[1:], "/")
		// The URL might have trailing path which we ignore for token verification but might use for validation.
		if sep := strings.Index(tokenStr, "/"); sep != -1 {
			tokenStr = tokenStr[:sep]
		}

		payload, err := verifyDownloadToken(tokenStr)
		if err != nil {
			http.Error(w, fmt.Sprintf("invalid signature: %v", err), http.StatusForbidden)
			return
		}

		filePath := payload.FilePath
		op, err := oplog.Get(payload.OpID)
		if err != nil {
			http.Error(w, "restore not found", http.StatusNotFound)
			return
		}

		switch typedOp := op.Op.(type) {
		case *v1.Operation_OperationIndexSnapshot:
			handleIndexSnapshotDownload(w, r, orchestrator, op, typedOp, filePath)
		case *v1.Operation_OperationRestore:
			handleRestoreDownload(w, r, op, typedOp, filePath)
		default:
			http.Error(w, "restore not found", http.StatusNotFound)
		}
	})
}

func handleIndexSnapshotDownload(w http.ResponseWriter, r *http.Request, orchestrator *orchestrator.Orchestrator, op *v1.Operation, indexOp *v1.Operation_OperationIndexSnapshot, filePath string) {
	// Resolve the repo by GUID; the op may have been recorded under a repo id
	// the repo is no longer configured with.
	repoID := op.RepoId
	if op.RepoGuid != "" {
		if byGuid, err := orchestrator.GetRepoByGUID(op.RepoGuid); err == nil {
			repoID = byGuid.Id
		}
	}

	repoCfg, err := orchestrator.GetRepo(repoID)
	if err != nil {
		http.Error(w, "error getting repo", http.StatusInternalServerError)
		return
	}

	if repoCfg.Guid != op.RepoGuid {
		http.Error(w, "repo GUID does not match", http.StatusNotFound)
		return
	}

	repo, err := orchestrator.GetRepoOrchestrator(repoID)
	if err != nil {
		http.Error(w, "error getting repo", http.StatusInternalServerError)
		return
	}

	snapshotID := indexOp.OperationIndexSnapshot.Snapshot.GetId()
	if snapshotID == "" || strings.HasPrefix(snapshotID, "-") {
		http.Error(w, "invalid snapshot ID", http.StatusBadRequest)
		return
	}

	dumpErrCh := make(chan error, 1)
	piper, pipew := io.Pipe()

	go func() {
		dumpErrCh <- repo.Dump(r.Context(), snapshotID, filePath, pipew)
		pipew.Close()
	}()

	firstBytesBuffer := bytes.NewBuffer(nil)
	_, err = io.CopyN(firstBytesBuffer, piper, 32*1024)
	if err != nil && !errors.Is(err, io.EOF) {
		zap.S().Errorf("error copying snapshot: %v", err)
		http.Error(w, fmt.Sprintf("error copying snapshot: %v", err), http.StatusInternalServerError)
		return
	}

	select {
	case dumpErr := <-dumpErrCh:
		if dumpErr != nil {
			zap.S().Errorf("error dumping snapshot: %v", dumpErr)
			http.Error(w, fmt.Sprintf("error dumping snapshot: %v", dumpErr), http.StatusInternalServerError)
			return
		}
	default:
	}

	if IsTarArchive(bytes.NewReader(firstBytesBuffer.Bytes())) && filepath.Ext(filePath) != ".tar" {
		setContentDisposition(w, filePath+".tar")
	} else if IsZipArchive(bytes.NewReader(firstBytesBuffer.Bytes())) && filepath.Ext(filePath) != ".zip" {
		setContentDisposition(w, filePath+".zip")
	} else {
		setContentDisposition(w, filePath)
	}
	w.Header().Set("Content-Transfer-Encoding", "binary")
	w.WriteHeader(http.StatusOK)

	if _, err := io.Copy(w, firstBytesBuffer); err != nil {
		zap.S().Errorf("error copying snapshot: %v", err)
		return
	}
	if _, err := io.Copy(w, piper); err != nil {
		zap.S().Errorf("error copying snapshot: %v", err)
	}
}

var errPathEscapesTarget = errors.New("path escapes restore target")

func isRelWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func resolveConfinedPath(root, rel string) (string, error) {
	resolvedRoot, err := filepath.EvalSymlinks(filepath.Clean(root))
	if err != nil {
		return "", err
	}
	candidate := filepath.Join(resolvedRoot, filepath.Clean(string(filepath.Separator)+rel))
	if !isRelWithin(resolvedRoot, candidate) {
		return "", errPathEscapesTarget
	}
	rawCandidate := filepath.Join(resolvedRoot, rel)
	if !isRelWithin(resolvedRoot, rawCandidate) {
		return "", errPathEscapesTarget
	}
	resolvedCandidate, err := filepath.EvalSymlinks(rawCandidate)
	if err != nil {
		return "", err
	}
	if !isRelWithin(resolvedRoot, resolvedCandidate) {
		return "", errPathEscapesTarget
	}
	return resolvedCandidate, nil
}

func handleRestoreDownload(w http.ResponseWriter, r *http.Request, op *v1.Operation, restoreOp *v1.Operation_OperationRestore, filePath string) {
	if op.GetOriginalInstanceKeyid() != "" {
		http.Error(w, "cannot download files for a remote restore operation", http.StatusForbidden)
		return
	}
	targetPath := restoreOp.OperationRestore.GetTarget()
	if targetPath == "" {
		http.Error(w, "restore target not found", http.StatusNotFound)
		return
	}
	fullPath, err := resolveConfinedPath(targetPath, filePath)
	if err != nil {
		if errors.Is(err, errPathEscapesTarget) {
			http.Error(w, "invalid file path", http.StatusForbidden)
			return
		}
		if errors.Is(err, os.ErrNotExist) {
			http.Error(w, "file not found", http.StatusNotFound)
			return
		}
		http.Error(w, fmt.Sprintf("error resolving restore path: %v", err), http.StatusInternalServerError)
		return
	}

	setContentDisposition(w, fmt.Sprintf("archive-%v.tar.gz", time.Now().Format("2006-01-02-15-04-05")))
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Transfer-Encoding", "binary")

	gzw, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		zap.S().Errorf("error creating gzip writer: %v", err)
		http.Error(w, "error creating gzip writer", http.StatusInternalServerError)
		return
	}
	defer gzw.Close()

	if err := tarDirectory(gzw, fullPath); err != nil {
		zap.S().Errorf("error creating tar archive: %v", err)
		http.Error(w, "error creating tar archive", http.StatusInternalServerError)
	}
}

func setContentDisposition(w http.ResponseWriter, filename string) {
	cd := mime.FormatMediaType("attachment", map[string]string{"filename": filename})
	w.Header().Set("Content-Disposition", cd)
}

func tarDirectory(w io.Writer, dirpath string) error {
	resolvedDir, err := filepath.EvalSymlinks(filepath.Clean(dirpath))
	if err != nil {
		return err
	}

	tw := tar.NewWriter(w)
	defer tw.Close()

	return filepath.Walk(resolvedDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}

		openPath := path
		headerInfo := info
		if info.Mode()&os.ModeSymlink != 0 {
			resolvedTarget, err := filepath.EvalSymlinks(path)
			if err != nil {
				return err
			}
			if !isRelWithin(resolvedDir, resolvedTarget) {
				return fmt.Errorf("%w: symlink %q points outside target", errPathEscapesTarget, path)
			}
			targetInfo, err := os.Stat(resolvedTarget)
			if err != nil {
				return err
			}
			if targetInfo.IsDir() {
				return nil
			}
			openPath = resolvedTarget
			headerInfo = targetInfo
		}

		// Create a new tar header
		header, err := tar.FileInfoHeader(headerInfo, headerInfo.Name())
		if err != nil {
			return fmt.Errorf("creating tar header for %s: %w", path, err)
		}

		// Update the name to be relative to the directory we're archiving
		relPath, err := filepath.Rel(resolvedDir, path)
		if err != nil {
			return fmt.Errorf("getting relative path for %s: %w", path, err)
		}
		header.Name = relPath

		// Write the header
		if err := tw.WriteHeader(header); err != nil {
			return fmt.Errorf("writing tar header for %s: %w", path, err)
		}

		// Open the file
		file, err := os.Open(openPath)
		if err != nil {
			return fmt.Errorf("opening file %s: %w", openPath, err)
		}
		defer file.Close()

		// Copy the file contents
		if _, err := io.Copy(tw, file); err != nil {
			return fmt.Errorf("copying file %s to tar archive: %w", openPath, err)
		}

		return nil
	})
}

func IsTarArchive(r io.Reader) bool {
	if r == nil {
		return false
	}

	tr := tar.NewReader(r)
	_, err := tr.Next()
	return err == nil
}

func IsZipArchive(r io.Reader) bool {
	// Use magic number
	var b [4]byte
	_, err := r.Read(b[:])
	if err != nil {
		return false
	}
	return bytes.Equal([]byte{0x50, 0x4B, 0x03, 0x04}, b[:])
}
