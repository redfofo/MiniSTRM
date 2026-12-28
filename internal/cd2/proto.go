package cd2

import (
	"encoding/binary"
	"fmt"
)

// Minimal protobuf wire-format encoder/decoder for the subset of CloudDrive2 RPCs
// defined in https://www.clouddrive2.com/api/clouddrive.proto.

const (
	wireVarint = 0
	wire64Bit  = 1
	wireBytes  = 2
	wire32Bit  = 5
)

func appendTag(dst []byte, fieldNum int, wireType int) []byte {
	return binary.AppendUvarint(dst, uint64(fieldNum)<<3|uint64(wireType))
}

func appendVarintField(dst []byte, fieldNum int, v uint64) []byte {
	dst = appendTag(dst, fieldNum, wireVarint)
	return binary.AppendUvarint(dst, v)
}

func appendBoolField(dst []byte, fieldNum int, v bool) []byte {
	var n uint64
	if v {
		n = 1
	}
	return appendVarintField(dst, fieldNum, n)
}

func appendStringField(dst []byte, fieldNum int, s string) []byte {
	if s == "" {
		return dst
	}
	dst = appendTag(dst, fieldNum, wireBytes)
	dst = binary.AppendUvarint(dst, uint64(len(s)))
	return append(dst, s...)
}

func appendBytesField(dst []byte, fieldNum int, b []byte) []byte {
	if len(b) == 0 {
		return dst
	}
	dst = appendTag(dst, fieldNum, wireBytes)
	dst = binary.AppendUvarint(dst, uint64(len(b)))
	return append(dst, b...)
}

func consumeField(buf []byte) (fieldNum int, wireType int, valVarint uint64, valBytes []byte, rest []byte, err error) {
	tag, n := binary.Uvarint(buf)
	if n <= 0 {
		return 0, 0, 0, nil, nil, fmt.Errorf("invalid protobuf tag")
	}
	buf = buf[n:]
	fieldNum = int(tag >> 3)
	wireType = int(tag & 0x07)
	if fieldNum <= 0 {
		return 0, 0, 0, nil, nil, fmt.Errorf("invalid protobuf field number: %d", fieldNum)
	}
	switch wireType {
	case wireVarint:
		v, m := binary.Uvarint(buf)
		if m <= 0 {
			return 0, 0, 0, nil, nil, fmt.Errorf("invalid protobuf varint for field %d", fieldNum)
		}
		return fieldNum, wireType, v, nil, buf[m:], nil
	case wire64Bit:
		if len(buf) < 8 {
			return 0, 0, 0, nil, nil, fmt.Errorf("truncated 64-bit field %d", fieldNum)
		}
		return fieldNum, wireType, binary.LittleEndian.Uint64(buf[:8]), buf[:8], buf[8:], nil
	case wireBytes:
		length, m := binary.Uvarint(buf)
		if m <= 0 || length > uint64(len(buf)-m) {
			return 0, 0, 0, nil, nil, fmt.Errorf("invalid length-delimited field %d", fieldNum)
		}
		end := m + int(length)
		return fieldNum, wireType, 0, buf[m:end], buf[end:], nil
	case wire32Bit:
		if len(buf) < 4 {
			return 0, 0, 0, nil, nil, fmt.Errorf("truncated 32-bit field %d", fieldNum)
		}
		return fieldNum, wireType, uint64(binary.LittleEndian.Uint32(buf[:4])), buf[:4], buf[4:], nil
	default:
		return 0, 0, 0, nil, nil, fmt.Errorf("unsupported protobuf wire type %d for field %d", wireType, fieldNum)
	}
}

// Message encoders matching clouddrive.proto.

func encodeListSubFileRequest(path string, forceRefresh bool) []byte {
	var b []byte
	b = appendStringField(b, 1, path)
	if forceRefresh {
		b = appendBoolField(b, 2, true)
	}
	return b
}

func encodeCreateFolderRequest(parentPath, folderName string) []byte {
	var b []byte
	b = appendStringField(b, 1, parentPath)
	b = appendStringField(b, 2, folderName)
	return b
}

func encodeCreateFileRequest(parentPath, fileName string) []byte {
	var b []byte
	b = appendStringField(b, 1, parentPath)
	b = appendStringField(b, 2, fileName)
	return b
}

func encodeWriteFileRequest(fileHandle, startPos uint64, data []byte, closeFile bool, uploadImmediately bool) []byte {
	b := make([]byte, 0, 48+len(data))
	if fileHandle != 0 {
		b = appendVarintField(b, 1, fileHandle)
	}
	if startPos != 0 {
		b = appendVarintField(b, 2, startPos)
	}
	if len(data) > 0 {
		b = appendVarintField(b, 3, uint64(len(data)))
		b = appendBytesField(b, 4, data)
	}
	if closeFile {
		b = appendBoolField(b, 5, true)
	}
	if uploadImmediately {
		b = appendBoolField(b, 6, true)
	}
	return b
}

func encodeCloseFileRequest(fileHandle uint64, uploadImmediately bool) []byte {
	var b []byte
	if fileHandle != 0 {
		b = appendVarintField(b, 1, fileHandle)
	}
	if uploadImmediately {
		b = appendBoolField(b, 2, true)
	}
	return b
}

// Message decoders matching clouddrive.proto.

func decodeSystemInfo(buf []byte) (SystemInfo, error) {
	var info SystemInfo
	for len(buf) > 0 {
		field, wt, v, raw, rest, err := consumeField(buf)
		if err != nil {
			return info, err
		}
		buf = rest
		switch {
		case field == 1 && wt == wireVarint:
			info.IsLogin = v != 0
		case field == 2 && wt == wireBytes:
			info.UserName = string(raw)
		case field == 3 && wt == wireVarint:
			info.SystemReady = v != 0
		case field == 4 && wt == wireBytes:
			info.SystemMessage = string(raw)
		case field == 5 && wt == wireVarint:
			info.HasError = v != 0
		case field == 10 && wt == wireBytes:
			info.FullUserName = string(raw)
		}
	}
	return info, nil
}

func decodeFileOperationResult(buf []byte) (FileOperationResult, error) {
	var res FileOperationResult
	for len(buf) > 0 {
		field, wt, v, raw, rest, err := consumeField(buf)
		if err != nil {
			return res, err
		}
		buf = rest
		switch {
		case field == 1 && wt == wireVarint:
			res.Success = v != 0
		case field == 2 && wt == wireBytes:
			res.ErrorMessage = string(raw)
		case field == 3 && wt == wireBytes:
			res.ResultFilePaths = append(res.ResultFilePaths, string(raw))
		}
	}
	return res, nil
}

func decodeCreateFileResult(buf []byte) (uint64, error) {
	var handle uint64
	for len(buf) > 0 {
		field, wt, v, _, rest, err := consumeField(buf)
		if err != nil {
			return 0, err
		}
		buf = rest
		if field == 1 && wt == wireVarint {
			handle = v
		}
	}
	return handle, nil
}

func decodeWriteFileResult(buf []byte) (uint64, error) {
	var written uint64
	for len(buf) > 0 {
		field, wt, v, _, rest, err := consumeField(buf)
		if err != nil {
			return 0, err
		}
		buf = rest
		if field == 1 && wt == wireVarint {
			written = v
		}
	}
	return written, nil
}

func decodeCloudDriveFile(buf []byte) (FileItem, error) {
	var item FileItem
	var sawFileType bool
	var fileTypeVal uint64
	for len(buf) > 0 {
		field, wt, v, raw, rest, err := consumeField(buf)
		if err != nil {
			return item, err
		}
		buf = rest
		switch {
		case field == 1 && wt == wireBytes:
			item.ID = string(raw)
		case field == 2 && wt == wireBytes:
			item.Name = string(raw)
		case field == 3 && wt == wireBytes:
			item.FullPath = string(raw)
		case field == 4 && wt == wireVarint:
			item.Size = int64(v)
		case field == 5 && wt == wireVarint:
			sawFileType = true
			fileTypeVal = v
		case field == 30 && wt == wireVarint:
			item.IsDirectory = v != 0
		case field == 32 && wt == wireVarint:
			item.IsCloudRoot = v != 0
		case field == 33 && wt == wireVarint:
			item.IsCloudDir = v != 0
		}
	}
	if !item.IsDirectory && (item.IsCloudRoot || item.IsCloudDir || (sawFileType && fileTypeVal == 0)) {
		item.IsDirectory = true
	}
	return item, nil
}

func decodeSubFilesReply(buf []byte) ([]FileItem, error) {
	var items []FileItem
	for len(buf) > 0 {
		field, wt, _, raw, rest, err := consumeField(buf)
		if err != nil {
			return items, err
		}
		buf = rest
		if field == 1 && wt == wireBytes {
			item, err := decodeCloudDriveFile(raw)
			if err != nil {
				return items, err
			}
			items = append(items, item)
		}
	}
	return items, nil
}

func decodeCreateFolderResult(buf []byte) (FileItem, FileOperationResult, error) {
	var folder FileItem
	var opRes FileOperationResult
	for len(buf) > 0 {
		field, wt, _, raw, rest, err := consumeField(buf)
		if err != nil {
			return folder, opRes, err
		}
		buf = rest
		switch {
		case field == 1 && wt == wireBytes:
			f, err := decodeCloudDriveFile(raw)
			if err != nil {
				return folder, opRes, err
			}
			folder = f
		case field == 2 && wt == wireBytes:
			r, err := decodeFileOperationResult(raw)
			if err != nil {
				return folder, opRes, err
			}
			opRes = r
		}
	}
	return folder, opRes, nil
}
