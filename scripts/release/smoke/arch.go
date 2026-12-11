package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

// binaryArch 从可执行文件的头部读出它面向的架构（Go 的 GOARCH 写法）。认得发布包会出现的三种格式：ELF
// （linux）、Mach-O（darwin）、PE（windows）。
func binaryArch(path string) (string, error) {
	f, err := os.Open(path) // #nosec G304 // 解开的发布包里的程序
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	arch, err := archOf(f)
	if err != nil {
		return "", fmt.Errorf("%s：%w", path, err)
	}
	return arch, nil
}

// checkArch 核对包里的程序确实是为这个架构编的。Intel 包在 Apple 芯片上、ARM 包在 x64 机器上都靠系统转译跑得
// 起来，包名与程序对不上时冒烟照样全过——这是唯一一处不核对就查不出来的地方。
func (r *run) checkArch() (string, error) {
	got, err := binaryArch(r.pkg.exe())
	if err != nil {
		return "", err
	}
	if got != r.opts.arch {
		return "", fmt.Errorf("包里是 %s 的程序，包名说的是 %s", got, r.opts.arch)
	}
	return got + " 的程序，与包名一致", nil
}

// archOf 判断一个可执行文件的架构。只读头部：ELF 读 20 字节、Mach-O 读 8 字节、PE 读 DOS 头指向的 COFF 头。
func archOf(ra io.ReaderAt) (string, error) {
	head := make([]byte, 4096)
	n, err := ra.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	head = head[:n]

	switch {
	case len(head) >= 20 && bytes.HasPrefix(head, []byte("\x7fELF")):
		var order binary.ByteOrder
		switch head[5] {
		case 1: // 小端
			order = binary.LittleEndian
		case 2:
			order = binary.BigEndian
		default:
			return "", fmt.Errorf("ELF 头里的字节序不认识：%d", head[5])
		}
		switch m := order.Uint16(head[18:20]); m {
		case 62:
			return "amd64", nil
		case 183:
			return "arm64", nil
		case 3:
			return "386", nil
		case 40:
			return "arm", nil
		default:
			return "", fmt.Errorf("ELF 头里的机器类型 %d 不认识", m)
		}

	case len(head) >= 8 && binary.BigEndian.Uint32(head) == 0xcafebabe:
		// 多个架构装在一起（universal / fat），发布包不该是这样
		return "", errors.New("是多个架构合在一起的程序，发布包应当只有一种架构")

	case len(head) >= 8 && (binary.BigEndian.Uint32(head) == 0xcffaedfe || binary.BigEndian.Uint32(head) == 0xcefaedfe):
		// Mach-O，64 位或 32 位，小端（Intel 与 Apple 芯片都是）
		switch cpu := binary.LittleEndian.Uint32(head[4:8]); cpu {
		case 0x01000007:
			return "amd64", nil
		case 0x0100000c:
			return "arm64", nil
		case 0x00000007:
			return "386", nil
		case 0x0000000c:
			return "arm", nil
		default:
			return "", fmt.Errorf("Mach-O 头里的 CPU 类型 0x%08x 不认识", cpu)
		}

	case len(head) >= 0x40 && head[0] == 'M' && head[1] == 'Z':
		// PE：DOS 头 0x3C 处指向 COFF 头，先是签名 PE\0\0，接着两字节机器类型
		off := int64(binary.LittleEndian.Uint32(head[0x3c:0x40]))
		coff := make([]byte, 6)
		if _, err := ra.ReadAt(coff, off); err != nil {
			return "", fmt.Errorf("读 PE 头：%w", err)
		}
		if !bytes.Equal(coff[:4], []byte("PE\x00\x00")) {
			return "", errors.New("PE 头的签名不对")
		}
		switch m := binary.LittleEndian.Uint16(coff[4:6]); m {
		case 0x8664:
			return "amd64", nil
		case 0xaa64:
			return "arm64", nil
		case 0x014c:
			return "386", nil
		case 0x01c4:
			return "arm", nil
		default:
			return "", fmt.Errorf("PE 头里的机器类型 0x%04x 不认识", m)
		}
	}
	if len(head) > 8 {
		head = head[:8]
	}
	return "", fmt.Errorf("不是认得的可执行文件（开头 % x）", head)
}
