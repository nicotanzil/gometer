package jmx

import (
	"encoding/csv"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"gometer/internal/config"
)

// Attachments are explicit source text, never paths for the importer to open.
type Attachment struct {
	Name     string `json:"name"`
	Content  string `json:"content"`
	Encoding string `json:"encoding"`
}
type FileInput struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Filename string `json:"filename"`
	Supplied bool   `json:"supplied"`
}

func validateAttachments(files map[string]Attachment) error {
	if len(files) > 20 {
		return fmt.Errorf("at most 20 CSV attachments may be supplied")
	}
	total := 0
	for id, file := range files {
		total += len(file.Content)
		if len(id) > 128 || len(file.Name) > 256 || !utf8.ValidString(file.Content) {
			return fmt.Errorf("invalid CSV attachment name or UTF-8 content")
		}
	}
	if total > config.MaxConfigBytes {
		return fmt.Errorf("combined CSV attachments exceed 1 MiB")
	}
	return nil
}

func (a *analyzer) csv(group *tree) *config.CSV {
	var found *tree
	for _, t := range group.children {
		if t.e.kind != "CSVDataSet" || t.e.attrs["enabled"] == "false" {
			continue
		}
		if found != nil {
			a.issue(t, "blocked", "Only one CSV Data Set per workload group is supported.")
			continue
		}
		found = t
	}
	if found == nil {
		return nil
	}
	t := found
	filename := a.resolve(t, t.e.value("filename"), true)
	file, supplied := a.options.Attachments[t.id]
	a.report.Files = append(a.report.Files, FileInput{ID: t.id, Name: t.e.attrs["testname"], Filename: filename, Supplied: supplied})
	if !supplied {
		a.report.MissingInputs++
		a.issue(t, "input", "Attach this CSV explicitly and choose UTF-8 encoding. The source path is never opened on the server.")
		return nil
	}
	for _, name := range []string{"ignoreFirstLine", "quotedData", "recycle", "stopThread"} {
		value := t.e.value(name)
		if value != "true" && value != "false" {
			a.issue(t, "blocked", "Set the CSV boolean explicitly to true or false: "+name)
			return nil
		}
	}
	encoding := t.e.value("fileEncoding")
	if encoding == "" {
		encoding = file.Encoding
	}
	if encoding == "" {
		a.report.MissingInputs++
		a.issue(t, "input", "Choose UTF-8 for this attachment; the source uses the platform-default encoding.")
		return nil
	}
	if !strings.EqualFold(encoding, "UTF-8") && !strings.EqualFold(encoding, "UTF8") {
		a.issue(t, "blocked", "Only explicitly selected UTF-8 CSV encoding is supported.")
		return nil
	}
	delimiter := t.e.value("delimiter")
	if delimiter == `\t` {
		delimiter = "\t"
	}
	if delimiter == "" {
		delimiter = ","
	}
	delim, n := utf8.DecodeRuneInString(delimiter)
	if n != len(delimiter) || delim == '\n' || delim == '\r' || delim == '"' || delim == 0 {
		a.issue(t, "blocked", "CSV delimiter must be one character other than a quote or newline.")
		return nil
	}
	sharing := "shared"
	switch t.e.value("shareMode") {
	case "shareMode.all", "shareMode.group":
	case "shareMode.thread":
		sharing = "per_user"
	default:
		a.issue(t, "blocked", "CSV sharing requires All threads, Current thread group, or Current thread.")
		return nil
	}
	eof := "recycle"
	if t.e.value("recycle") != "true" {
		if t.e.value("stopThread") != "true" {
			a.issue(t, "blocked", "CSV EOF sentinel values are unsupported; choose recycling or Stop thread on EOF.")
			return nil
		}
		eof = "stop_user"
	}
	text := strings.TrimPrefix(file.Content, "\ufeff")
	if text != file.Content {
		a.issue(t, "blocked", "CSV byte-order marks require an explicit source-encoding normalization mapping.")
		return nil
	}
	normalizedLines := strings.ReplaceAll(text, "\r\n", "\n")
	if strings.Contains(normalizedLines, "\n\n") || strings.ContainsRune(normalizedLines, '\r') {
		a.issue(t, "blocked", "Blank CSV records and bare carriage-return line endings require a reviewed mapping.")
		return nil
	}
	var records [][]string
	cells := 0
	appendRecord := func(row []string) bool {
		cells += len(row)
		if len(records) >= config.MaxCSVRows+1 || len(row) > config.MaxCSVColumns || cells > config.MaxCSVCells+config.MaxCSVColumns {
			a.issue(t, "blocked", "CSV attachment exceeds native row, column or cell limits.")
			return false
		}
		records = append(records, row)
		return true
	}
	if t.e.value("quotedData") == "true" {
		reader := csv.NewReader(strings.NewReader(text))
		reader.Comma = delim
		reader.FieldsPerRecord = -1
		for {
			row, err := reader.Read()
			if err == io.EOF {
				break
			}
			if err != nil {
				a.issue(t, "blocked", "Invalid quoted CSV attachment.")
				return nil
			}
			if !appendRecord(row) {
				return nil
			}
		}
	} else {
		for _, line := range strings.Split(strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n") {
			if line == "" || strings.ContainsRune(line, '\r') {
				a.issue(t, "blocked", "Blank CSV records and bare carriage-return line endings require a reviewed mapping.")
				return nil
			}
			if !appendRecord(strings.SplitN(line, delimiter, config.MaxCSVColumns+1)) {
				return nil
			}
		}
	}
	var headers []string
	if names := t.e.value("variableNames"); names != "" {
		headers = strings.Split(names, ",")
		if t.e.value("ignoreFirstLine") == "true" && len(records) > 0 {
			records = records[1:]
		}
	} else if len(records) > 0 {
		headers = records[0]
		records = records[1:]
	}
	if len(headers) == 0 || len(records) == 0 {
		a.issue(t, "blocked", "CSV attachment needs column names and at least one data row.")
		return nil
	}
	for i := range headers {
		headers[i] = strings.TrimSpace(headers[i])
	}
	for _, row := range records {
		if len(row) != len(headers) {
			a.issue(t, "blocked", "CSV records must match the declared columns; JMeter short-row value retention is not supported.")
			return nil
		}
	}
	var content strings.Builder
	writer := csv.NewWriter(&content)
	_ = writer.Write(headers)
	for _, row := range records {
		_ = writer.Write(row)
	}
	writer.Flush()
	result := &config.CSV{Name: filepath.Base(file.Name), Content: content.String(), Sharing: sharing, OnEOF: eof}
	if result.Name == "." || result.Name == "" {
		result.Name = "attached.csv"
	}
	if _, err := config.CompileCSV(*result); err != nil {
		a.issue(t, "blocked", "CSV attachment: "+err.Error())
		return nil
	}
	a.issue(t, "mapped", "Explicitly attached UTF-8 CSV is normalized to native embedded rows without consuming the first data record. Source sharing, quoting and EOF settings are preserved within the supported subset.")
	return result
}
