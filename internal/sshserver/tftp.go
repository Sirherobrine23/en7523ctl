package sshserver

import (
	"fmt"
	"io"
	"strings"
	"time"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/tftpd"
)

// AttachTFTP publishes a running TFTP server to the SSH console. It is
// optional: without it the `tftp` command reports that the server is disabled.
func (s *Server) AttachTFTP(server *tftpd.Server) { s.tftp = server }

func (s *Server) executeTFTP(ch io.Writer, args []string) int {
	if s.tftp == nil {
		io.WriteString(ch, "tftp server is not running; it starts with the daemon unless tftp.enabled is false or `serve --no-tftp` was used\r\n")
		return 1
	}
	action := "status"
	if len(args) >= 2 {
		action = strings.ToLower(args[1])
	}
	switch action {
	case "status", "transfers":
		s.printTFTPStatus(ch)
		return 0
	case "ls", "list", "files":
		subdir := ""
		if len(args) >= 3 {
			subdir = args[2]
		}
		return s.printTFTPFiles(ch, subdir)
	case "find", "resolve", "which":
		if len(args) != 3 {
			io.WriteString(ch, "usage: tftp find <filename>\r\n")
			return 2
		}
		path, err := s.tftp.Find(args[2])
		if err != nil {
			fmt.Fprintf(ch, "not found: %v\r\n", err)
			return 1
		}
		fmt.Fprintf(ch, "%s\r\n", path)
		return 0
	case "help":
		io.WriteString(ch, "Usage:\r\n  tftp [status]        show listen address, directories, counters, and transfers\r\n  tftp ls [subdir]     list files in every served directory\r\n  tftp find <file>     show which file a read request would return\r\n")
		return 0
	default:
		fmt.Fprintf(ch, "unknown tftp subcommand %q; use status or ls\r\n", args[1])
		return 2
	}
}

func (s *Server) printTFTPStatus(ch io.Writer) {
	mode := "read-only"
	if s.tftp.Writable() {
		mode = "read-write"
	}
	lookup := "exact"
	if s.tftp.Recursive() {
		lookup = fmt.Sprintf("recursive(depth=%d)", s.tftp.MaxLookupDepth())
	}
	fmt.Fprintf(ch, "tftp listen=%s engine=%s mode=%s lookup=%s\r\n", s.tftp.Addr(), s.tftp.Engine(), mode, lookup)
	fmt.Fprintf(ch, "root=%q upload_dir=%q\r\n", s.tftp.Root(), s.tftp.UploadDir())
	if dirs := s.tftp.SearchDirs(); len(dirs) > 1 {
		fmt.Fprintf(ch, "search=%s\r\n", strings.Join(dirs, ":"))
	}

	stats := s.tftp.Stats()
	fmt.Fprintf(ch, "transfers reads=%d writes=%d errors=%d sent=%s received=%s\r\n",
		stats.Reads, stats.Writes, stats.Errors, formatBytes(int64(stats.BytesSent)), formatBytes(int64(stats.BytesReceived)))

	active := s.tftp.Transfers()
	if len(active) == 0 {
		io.WriteString(ch, "active: none\r\n")
	} else {
		io.WriteString(ch, "active:\r\n")
		for _, transfer := range active {
			fmt.Fprintf(ch, "  #%d %-5s client=%s file=%q %s %s\r\n",
				transfer.ID, transfer.Operation, transfer.Client, transfer.File,
				formatProgress(transfer.Bytes, transfer.Total),
				formatRate(transfer.Bytes, transfer.Duration()))
		}
	}

	recent := s.tftp.Recent()
	if len(recent) == 0 {
		return
	}
	io.WriteString(ch, "recent:\r\n")
	for i := len(recent) - 1; i >= 0; i-- {
		transfer := recent[i]
		fmt.Fprintf(ch, "  #%d %-5s client=%s file=%q %s in %s",
			transfer.ID, transfer.Operation, transfer.Client, transfer.File,
			formatBytes(transfer.Bytes), transfer.Duration().Round(time.Millisecond))
		if transfer.Error != "" {
			fmt.Fprintf(ch, " error=%q", transfer.Error)
		}
		io.WriteString(ch, "\r\n")
	}
}

func (s *Server) printTFTPFiles(ch io.Writer, subdir string) int {
	entries, err := s.tftp.List(subdir)
	if err != nil {
		fmt.Fprintf(ch, "cannot list tftp directory: %v\r\n", err)
		return 1
	}
	if len(entries) == 0 {
		io.WriteString(ch, "directory is empty\r\n")
		return 0
	}
	current := ""
	multiple := len(s.tftp.SearchDirs()) > 1
	for _, entry := range entries {
		if multiple && entry.Dir != current {
			current = entry.Dir
			fmt.Fprintf(ch, "%s:\r\n", current)
		}
		size := "-"
		if !entry.IsDir {
			size = formatBytes(entry.Size)
		}
		fmt.Fprintf(ch, "%-40s %10s  %s\r\n", entry.Name, size, entry.Modified.Format("2006-01-02 15:04:05"))
	}
	return 0
}

func formatBytes(bytes int64) string {
	switch {
	case bytes >= 1<<30:
		return fmt.Sprintf("%.2f GiB", float64(bytes)/(1<<30))
	case bytes >= 1<<20:
		return fmt.Sprintf("%.2f MiB", float64(bytes)/(1<<20))
	case bytes >= 1<<10:
		return fmt.Sprintf("%.2f KiB", float64(bytes)/(1<<10))
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

func formatProgress(current, total int64) string {
	if total <= 0 {
		return formatBytes(current)
	}
	percent := float64(current) / float64(total) * 100
	return fmt.Sprintf("%s/%s (%.0f%%)", formatBytes(current), formatBytes(total), percent)
}

func formatRate(bytes int64, elapsed time.Duration) string {
	if elapsed <= 0 || bytes <= 0 {
		return "0 B/s"
	}
	return formatBytes(int64(float64(bytes)/elapsed.Seconds())) + "/s"
}
