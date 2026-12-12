package wechat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

// WeChat voice is SILK v3, which no model reads: it is transcoded to MP3
// with silk_v3_decoder and lame (installed in the server image). Without
// them the voice is forwarded as a SILK file.

// silkRate is WeChat's 24 kHz mono; lame is told the same rate.
const silkRate = 24000

var transcoders = sync.OnceValue(func() bool {
	_, err1 := exec.LookPath("silk_v3_decoder")
	_, err2 := exec.LookPath("lame")
	return err1 == nil && err2 == nil
})

// silkToMP3 transcodes a SILK voice message to 32 kbps mono MP3.
func silkToMP3(ctx context.Context, silk []byte) ([]byte, error) {
	if !transcoders() {
		return nil, errors.New("silk_v3_decoder or lame is not installed")
	}
	dir, err := os.MkdirTemp("", "wechat-voice-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	in, pcm := dir+"/in.silk", dir+"/out.pcm"
	if err := os.WriteFile(in, silk, 0o600); err != nil {
		return nil, err
	}
	rate := strconv.Itoa(silkRate)
	if _, err := run(ctx, "silk_v3_decoder", in, pcm, "-Fs_API", rate, "-quiet"); err != nil {
		return nil, err
	}
	// The decoder exits 0 on bad input; an empty output is the signal.
	if fi, err := os.Stat(pcm); err != nil || fi.Size() == 0 {
		return nil, errors.New("silk_v3_decoder produced no audio")
	}
	mp3, err := run(ctx, "lame", "-r", "--signed", "--little-endian", "-s", strconv.Itoa(silkRate/1000),
		"-m", "m", "-b", "32", "--silent", pcm, "-")
	if err != nil {
		return nil, err
	}
	if len(mp3) == 0 {
		return nil, errors.New("lame produced no audio")
	}
	return mp3, nil
}

func run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		// The decoder reports on stdout, lame on stderr.
		return nil, fmt.Errorf("%s: %w (%.256s %.256s)", name, err, stdout.String(), stderr.String())
	}
	return stdout.Bytes(), nil
}
