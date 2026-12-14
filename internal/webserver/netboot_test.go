package webserver_test

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/bootpd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/daemonclient"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/seriald"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/tftpd"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/webserver"
)

func TestNetbootOverrideAndTempUploadFlow(t *testing.T) {
	tftpRoot := t.TempDir()
	diskFile := filepath.Join(tftpRoot, "default.bin")
	if err := os.WriteFile(diskFile, []byte("disk-default-image"), 0o644); err != nil {
		t.Fatal(err)
	}
	altDiskFile := filepath.Join(tftpRoot, "alt.bin")
	if err := os.WriteFile(altDiskFile, []byte("disk-alt-image"), 0o644); err != nil {
		t.Fatal(err)
	}

	tftpSrv, err := tftpd.New(config.TFTPConfig{Root: tftpRoot})
	if err != nil {
		t.Fatalf("tftpd.New: %v", err)
	}
	defer tftpSrv.ClearAllOverrides()

	nbSrv, err := bootpd.New(config.NetbootConfig{
		ServerIP:   "192.168.1.10",
		Netmask:    "255.255.255.0",
		RangeStart: "192.168.1.100",
		RangeEnd:   "192.168.1.110",
		BootFile:   "default.bin",
	})
	if err != nil {
		t.Fatalf("bootpd.New: %v", err)
	}

	hub, err := seriald.NewHub(config.DaemonConfig{
		LogDir: t.TempDir(),
	}, false)
	if err != nil {
		t.Fatalf("seriald.NewHub: %v", err)
	}

	webSrv, err := webserver.New(config.WebConfig{
		Enabled:        true,
		Listen:         "127.0.0.1:0",
		MaxUploadBytes: 1 << 20,
	}, hub)
	if err != nil {
		t.Fatalf("webserver.New: %v", err)
	}
	webSrv.AttachTFTP(tftpSrv)
	webSrv.AttachNetboot(nbSrv)

	ts := httptest.NewServer(webSrv.Handler())
	defer ts.Close()

	client, err := daemonclient.New(ts.URL, "")
	if err != nil {
		t.Fatalf("daemonclient.New: %v", err)
	}
	ctx := context.Background()

	// 1. Initial status reflects config default.
	st, err := client.NetbootStatus(ctx)
	if err != nil {
		t.Fatalf("NetbootStatus: %v", err)
	}
	if st.ActiveBootFile != "default.bin" || st.ConfigBootFile != "default.bin" || st.Overridden {
		t.Fatalf("unexpected initial status: %+v", st)
	}

	// 2. Override with another file in TFTP root.
	st, err = client.SetNetbootFile(ctx, "alt.bin")
	if err != nil {
		t.Fatalf("SetNetbootFile(alt.bin): %v", err)
	}
	if st.ActiveBootFile != "alt.bin" || !st.Overridden || st.TempFile {
		t.Fatalf("unexpected status after SetNetbootFile: %+v", st)
	}

	// Nonexistent remote file is rejected.
	if _, err := client.SetNetbootFile(ctx, "missing.bin"); err == nil {
		t.Fatalf("expected error for missing.bin, got nil")
	}

	// 3. Upload local file with the SAME name as default.bin -> stored in temp
	// file without overwriting diskFile in tftpRoot.
	localDir := t.TempDir()
	localUpload := filepath.Join(localDir, "default.bin")
	if err := os.WriteFile(localUpload, []byte("uploaded-temp-initramfs"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err = client.UploadNetbootFile(ctx, localUpload, "default.bin")
	if err != nil {
		t.Fatalf("UploadNetbootFile: %v", err)
	}
	if st.ActiveBootFile != "default.bin" || !st.Overridden || !st.TempFile {
		t.Fatalf("unexpected status after upload: %+v", st)
	}

	// Verify TFTP resolves default.bin to the temp file with uploaded contents.
	resolvedPath, err := tftpSrv.Find("default.bin")
	if err != nil {
		t.Fatalf("tftpSrv.Find(default.bin): %v", err)
	}
	if resolvedPath == diskFile {
		t.Fatalf("expected temp override path, got diskFile %s", diskFile)
	}
	gotTemp, err := os.ReadFile(resolvedPath)
	if err != nil {
		t.Fatalf("ReadFile temp: %v", err)
	}
	if string(gotTemp) != "uploaded-temp-initramfs" {
		t.Fatalf("temp contents=%q, want uploaded-temp-initramfs", string(gotTemp))
	}
	// Verify diskFile in tftp.root was NOT overwritten.
	gotDisk, err := os.ReadFile(diskFile)
	if err != nil {
		t.Fatalf("ReadFile disk: %v", err)
	}
	if string(gotDisk) != "disk-default-image" {
		t.Fatalf("diskFile was modified: %q", string(gotDisk))
	}

	// 4. Reset -> deletes temp file and reverts TFTP + BOOTP to config default.
	st, err = client.ResetNetbootFile(ctx)
	if err != nil {
		t.Fatalf("ResetNetbootFile: %v", err)
	}
	if st.ActiveBootFile != "default.bin" || st.Overridden || st.TempFile {
		t.Fatalf("unexpected status after reset: %+v", st)
	}
	if _, err := os.Stat(resolvedPath); !os.IsNotExist(err) {
		t.Fatalf("expected temp file %s to be deleted after reset, stat err=%v", resolvedPath, err)
	}
	revertedPath, err := tftpSrv.Find("default.bin")
	if err != nil {
		t.Fatalf("tftpSrv.Find after reset: %v", err)
	}
	if revertedPath != diskFile {
		t.Fatalf("revertedPath=%s, want %s", revertedPath, diskFile)
	}
}
