package main

import (
	"encoding/base64"
	"fmt"
	"os"
	"unicode/utf8"
)

func resolveWriteContent(contentFlag, fileFlag string, positional []string, stdin *os.File) (string, error) {
	sourceCount := 0
	if contentFlag != "" {
		sourceCount++
	}
	if fileFlag != "" {
		sourceCount++
	}
	if len(positional) > 0 {
		sourceCount++
	}
	if sourceCount > 1 {
		return "", fmt.Errorf("write content source is ambiguous; use only one of --content, --file, stdin, or positional content")
	}

	switch {
	case contentFlag != "":
		return contentFlag, nil
	case fileFlag != "":
		if fileFlag == "-" {
			data, err := readLimitedBody(stdin, maxCLIWriteFileBytes, "stdin write content")
			if err != nil {
				return "", fmt.Errorf("read stdin failed: %w", err)
			}
			return string(data), nil
		}
		f, err := os.Open(fileFlag)
		if err != nil {
			return "", fmt.Errorf("read %s failed: %w", fileFlag, err)
		}
		defer f.Close()
		data, err := readLimitedBody(f, maxCLIWriteFileBytes, fileFlag)
		if err != nil {
			return "", fmt.Errorf("read %s failed: %w", fileFlag, err)
		}
		return string(data), nil
	case len(positional) > 0:
		return positional[0], nil
	default:
		stat, err := stdin.Stat()
		if err == nil && (stat.Mode()&os.ModeCharDevice) == 0 {
			data, err := readLimitedBody(stdin, maxCLIWriteFileBytes, "stdin write content")
			if err != nil {
				return "", fmt.Errorf("read stdin failed: %w", err)
			}
			return string(data), nil
		}
		return "", fmt.Errorf("content required for write; use --content, --file, stdin, or positional content")
	}
}

// encodeWriteContent keeps every file byte across JSON-RPC. encoding/json
// replaces invalid UTF-8 inside a string, which grows binary chunks and drops
// the original bytes. Valid UTF-8, including NUL, stays a raw content string.
func encodeWriteContent(data []byte) (content, encoding string) {
	if utf8.Valid(data) {
		return string(data), ""
	}
	return base64.StdEncoding.EncodeToString(data), "base64"
}
