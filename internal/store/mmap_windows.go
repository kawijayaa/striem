package store

import (
	"os"
	"syscall"
	"unsafe"
)

// mapFile maps a file read-only, until unmapFile. Windows refuses to delete
// or change a mapped file.
func mapFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() == 0 {
		return []byte{}, nil
	}
	mapping, err := syscall.CreateFileMapping(syscall.Handle(f.Fd()), nil, syscall.PAGE_READONLY, 0, 0, nil)
	if err != nil {
		return nil, os.NewSyscallError("CreateFileMapping", err)
	}
	// The view keeps the mapping.
	defer syscall.CloseHandle(mapping)
	view, err := syscall.MapViewOfFile(mapping, syscall.FILE_MAP_READ, 0, 0, uintptr(info.Size()))
	if err != nil {
		return nil, os.NewSyscallError("MapViewOfFile", err)
	}
	// The address is not the garbage collector's, which vet cannot tell from
	// a plain conversion.
	return unsafe.Slice(*(**byte)(unsafe.Pointer(&view)), info.Size()), nil
}

func unmapFile(data []byte) {
	if len(data) > 0 {
		syscall.UnmapViewOfFile(uintptr(unsafe.Pointer(&data[0])))
	}
}
