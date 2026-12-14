package discord

import (
	"fmt"
	"io"
	"os"
)

func dial(i int) (io.ReadWriteCloser, error) {
	return os.OpenFile(fmt.Sprintf(`\\.\pipe\discord-ipc-%d`, i), os.O_RDWR, 0)
}
