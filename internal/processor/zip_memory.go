// processor/zip_memory.go
package processor

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

// Limits that protect the server against zip bombs: the ZIPs come from any
// sender's email, so every size is untrusted. A real DIAN invoice XML is a few
// hundred KB and its PDF a few MB.
const (
	maxZipEntrySize  = 20 << 20 // 20 MB per extracted file
	maxZipTotalSize  = 60 << 20 // 60 MB extracted per ZIP
	maxZipEntryCount = 50       // XML/PDF entries read per ZIP
)

// UnzipResult holds the files extracted from a DIAN invoice ZIP.
// A ZIP may contain the XML document plus a PDF visualisation.
type UnzipResult struct {
	XMLFiles [][]byte
	PDFFiles [][]byte
}

// UnzipInMemoryAll extracts both XML and PDF files from a ZIP archive in memory.
// Entries larger than maxZipEntrySize are skipped, and reading stops once
// maxZipTotalSize or maxZipEntryCount is reached. The declared size in the ZIP
// header is not trusted: every read is capped with an io.LimitReader.
func UnzipInMemoryAll(zipData []byte) (UnzipResult, error) {
	r, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return UnzipResult{}, fmt.Errorf("no se pudo leer el ZIP: %w", err)
	}

	var result UnzipResult
	var total int64
	entries := 0
	for _, f := range r.File {
		ext := strings.ToLower(filepath.Ext(f.Name))
		if ext != ".xml" && ext != ".pdf" {
			continue
		}
		if entries >= maxZipEntryCount {
			break
		}
		if f.UncompressedSize64 > maxZipEntrySize {
			continue
		}
		entries++
		data, err := readZipEntry(f, maxZipEntrySize)
		if err != nil || len(data) == 0 {
			continue
		}
		total += int64(len(data))
		if total > maxZipTotalSize {
			return result, fmt.Errorf("el ZIP supera el tamaño máximo descomprimido (%d MB)", maxZipTotalSize>>20)
		}
		switch ext {
		case ".xml":
			result.XMLFiles = append(result.XMLFiles, data)
		case ".pdf":
			result.PDFFiles = append(result.PDFFiles, data)
		}
	}
	return result, nil
}

// readZipEntry reads one entry, failing if it decompresses to more than limit
// bytes (a lying header cannot make it allocate more than limit+1).
func readZipEntry(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("entrada %s demasiado grande", f.Name)
	}
	return data, nil
}

// UnzipInMemory extracts all XML files from a ZIP archive in memory.
// Kept for backward compatibility; delegates to UnzipInMemoryAll.
func UnzipInMemory(zipData []byte) ([][]byte, error) {
	res, err := UnzipInMemoryAll(zipData)
	return res.XMLFiles, err
}
