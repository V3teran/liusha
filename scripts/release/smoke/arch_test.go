package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"runtime"
	"strings"
	"testing"
)

// 三种可执行文件格式的头部各造几个，架构认得出来；认不出的报错而不是当成某个架构。
func TestArchOf(t *testing.T) {
	cases := []struct {
		name string
		head []byte
		want string // 空表示应当报错
	}{
		{"ELF 64 位 amd64", elf(62), "amd64"},
		{"ELF 64 位 arm64", elf(183), "arm64"},
		{"Mach-O 64 位 Intel", macho(0x01000007), "amd64"},
		{"Mach-O 64 位 Apple 芯片", macho(0x0100000c), "arm64"},
		{"PE x64", pe(0x8664), "amd64"},
		{"PE arm64", pe(0xaa64), "arm64"},
		{"多个架构合在一起", append([]byte{0xca, 0xfe, 0xba, 0xbe}, make([]byte, 32)...), ""},
		{"不是可执行文件", []byte("#!/bin/sh\necho hi\n"), ""},
		{"太短", []byte{0x7f}, ""},
	}
	for _, c := range cases {
		got, err := archOf(bytes.NewReader(c.head))
		if c.want == "" {
			if err == nil {
				t.Errorf("%s：认成了 %s，应当报错", c.name, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s：%v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s：认成 %s，应为 %s", c.name, got, c.want)
		}
	}
}

// 真的可执行文件：冒烟程序自己就是一个（在哪个平台上跑就是哪个架构）。
func TestBinaryArchOfSelf(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	got, err := binaryArch(self)
	if err != nil {
		t.Fatal(err)
	}
	if got != runtime.GOARCH {
		t.Errorf("本机程序认成 %s，应为 %s", got, runtime.GOARCH)
	}
}

// elf 造一个 64 位 ELF 头，机器类型给定。
func elf(machine uint16) []byte {
	b := make([]byte, 64)
	copy(b, "\x7fELF")
	b[4], b[5] = 2, 1 // 64 位、小端
	binary.LittleEndian.PutUint16(b[18:20], machine)
	return b
}

// macho 造一个 64 位 Mach-O 头（小端），CPU 类型给定。
func macho(cpu uint32) []byte {
	b := make([]byte, 32)
	binary.BigEndian.PutUint32(b, 0xcffaedfe) // 头四个字节按文件里的顺序是 CF FA ED FE
	binary.LittleEndian.PutUint32(b[4:8], cpu)
	return b
}

// pe 造一个 PE 头：DOS 头在 0x3C 处指向 COFF 头，机器类型给定。
func pe(machine uint16) []byte {
	b := make([]byte, 0x80)
	copy(b, "MZ")
	binary.LittleEndian.PutUint32(b[0x3c:0x40], 0x40)
	copy(b[0x40:], "PE\x00\x00")
	binary.LittleEndian.PutUint16(b[0x44:0x46], machine)
	return b
}

// 架构对不上时给的说法里带着两个架构，照它就能看出包装错了。
func TestCheckArchMismatch(t *testing.T) {
	r := &run{opts: options{arch: "arm64"}, pkg: &install{dir: t.TempDir()}}
	exe := r.pkg.exe()
	if err := os.WriteFile(exe, pe(0x8664), 0o600); err != nil { // 包里放一个 x64 的 PE
		t.Fatal(err)
	}
	_, err := r.checkArch()
	if err == nil {
		t.Fatal("架构对不上却通过了")
	}
	for _, want := range []string{"amd64", "arm64"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("说法里应当有 %s：%v", want, err)
		}
	}
}
