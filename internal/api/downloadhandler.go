package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/ioutil"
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
			handleRestoreDownload(w, r, typedOp, filePath)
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

	streamSnapshotDownload(w, r, filePath, func(ctx context.Context, out io.Writer) error {
		return repo.Dump(ctx, indexOp.OperationIndexSnapshot.Snapshot.GetId(), filePath, out)
	})
}

func downloadBaseName(filePath string) string {
	normalized := strings.ReplaceAll(filePath, "\\", "/")
	trimmed := strings.TrimRight(normalized, "/")
	if trimmed == "" {
		return "snapshot"
	}
	base := path.Base(trimmed)
	if base == "" || base == "." || base == ".." || base == "/" {
		return "snapshot"
	}
	return base
}

func streamSnapshotDownload(w http.ResponseWriter, r *http.Request, filePath string, dump func(ctx context.Context, output io.Writer) error) {
	piper, pipew := io.Pipe()
	defer piper.Close()

	go func() {
		if err := dump(r.Context(), pipew); err != nil {
			pipew.CloseWithError(fmt.Errorf("dump snapshot: %w", err))
			return
		}
		pipew.Close()
	}()

	firstBytesBuffer := bytes.NewBuffer(nil)
	_, err := io.CopyN(firstBytesBuffer, piper, 32*1024)
	if err != nil && err != io.EOF {
		zap.S().Errorf("error dumping snapshot: %v", err)
		http.Error(w, fmt.Sprintf("error dumping snapshot: %v", err), http.StatusInternalServerError)
		return
	}

	baseName := downloadBaseName(filePath)
	if IsTarArchive(bytes.NewReader(firstBytesBuffer.Bytes())) && !strings.EqualFold(path.Ext(baseName), ".tar") {
		setContentDisposition(w, baseName+".tar")
	} else if IsZipArchive(bytes.NewReader(firstBytesBuffer.Bytes())) && !strings.EqualFold(path.Ext(baseName), ".zip") {
		setContentDisposition(w, baseName+".zip")
	} else {
		setContentDisposition(w, baseName)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Transfer-Encoding", "binary")
	w.WriteHeader(http.StatusOK)

	if _, err := io.Copy(w, firstBytesBuffer); err != nil {
		zap.S().Errorf("error copying snapshot: %v", err)
		return
	}
	if _, err := io.Copy(w, piper); err != nil {
		zap.S().Errorf("error copying snapshot: %v", err)
		if r.Context().Err() == nil {
			panic(http.ErrAbortHandler)
		}
	}
}

func handleRestoreDownload(w http.ResponseWriter, r *http.Request, op *v1.Operation_OperationRestore, filePath string) {
	targetPath := op.OperationRestore.GetTarget()
	if targetPath == "" {
		http.Error(w, "restore target not found", http.StatusNotFound)
		return
	}
	cleanTarget, err := filepath.Abs(targetPath)
	if err != nil {
		http.Error(w, "invalid restore target", http.StatusInternalServerError)
		return
	}
	fullPath := cleanTarget
	if filePath != "" {
		if !filepath.IsLocal(filePath) {
			http.Error(w, "invalid restore path", http.StatusBadRequest)
			return
		}
		candidate := filepath.Join(cleanTarget, filePath)
		if candidate != cleanTarget {
			if !strings.HasPrefix(candidate, strings.TrimRight(cleanTarget, string(filepath.Separator))+string(filepath.Separator)) {
				http.Error(w, "invalid restore path", http.StatusBadRequest)
				return
			}
			fullPath = candidate
		}
	}
	if _, err := os.Lstat(fullPath); errors.Is(err, os.ErrNotExist) {
		http.Error(w, "restore path not found", http.StatusNotFound)
		return
	} else if err != nil {
		zap.S().Errorf("error accessing restore path %q: %v", fullPath, err)
		http.Error(w, "error accessing restore path", http.StatusInternalServerError)
		return
	}

	tw := &ioutil.SizeTrackingWriter{Writer: w}
	gzw, err := gzip.NewWriterLevel(tw, gzip.BestSpeed)
	if err != nil {
		zap.S().Errorf("error creating gzip writer: %v", err)
		http.Error(w, "error creating gzip writer", http.StatusInternalServerError)
		return
	}

	setContentDisposition(w, fmt.Sprintf("archive-%v.tar.gz", time.Now().Format("2006-01-02-15-04-05")))
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Transfer-Encoding", "binary")

	if err = tarDirectory(gzw, fullPath); err == nil {
		err = gzw.Close()
	}
	if err != nil {
		zap.S().Errorf("error creating tar archive: %v", err)
		if tw.Size() > 0 {
			if r.Context().Err() == nil {
				panic(http.ErrAbortHandler)
			}
			return
		}
		w.Header().Del("Content-Disposition")
		w.Header().Del("Content-Transfer-Encoding")
		http.Error(w, "error creating tar archive", http.StatusInternalServerError)
	}
}

func setContentDisposition(w http.ResponseWriter, filename string) {
	cd := mime.FormatMediaType("attachment", map[string]string{"filename": filename})
	w.Header().Set("Content-Disposition", cd)
}

func tarDirectory(w io.Writer, dirpath string) error {
	tw := tar.NewWriter(w)

	err := filepath.Walk(dirpath, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		mode, linkTarget := info.Mode(), ""
		if mode&os.ModeSymlink != 0 {
			if linkTarget, err = os.Readlink(path); err != nil {
				return fmt.Errorf("reading symlink %s: %w", path, err)
			}
		} else if !mode.IsRegular() {
			return nil // Skip FIFOs, sockets, and device nodes.
		}

		// Create a new tar header
		header, err := tar.FileInfoHeader(info, linkTarget)
		if err != nil {
			return fmt.Errorf("creating tar header for %s: %w", path, err)
		}

		// Update the name to be relative to the directory we're archiving
		relPath, err := filepath.Rel(dirpath, path)
		if err != nil {
			return fmt.Errorf("getting relative path for %s: %w", path, err)
		}
		if relPath == "." {
			relPath = info.Name()
		}
		header.Name = filepath.ToSlash(relPath)

		var file *os.File
		if mode.IsRegular() {
			if file, err = os.Open(path); err != nil {
				return fmt.Errorf("opening file %s: %w", path, err)
			}
			defer file.Close()
		}

		// Write the header
		if err := tw.WriteHeader(header); err != nil {
			return fmt.Errorf("writing tar header for %s: %w", path, err)
		}

		// Copy the file contents
		if file != nil {
			if _, err := io.Copy(tw, file); err != nil {
				return fmt.Errorf("copying file %s to tar archive: %w", path, err)
			}
		}

		return nil
	})
	if err != nil {
		return err
	}
	return tw.Close()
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
	if r == nil {
		return false
	}
	// Use magic number
	var b [4]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return false
	}
	return bytes.Equal([]byte{0x50, 0x4B, 0x03, 0x04}, b[:])
}
