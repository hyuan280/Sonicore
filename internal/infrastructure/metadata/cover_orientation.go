package metadata

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
)

func webpOrientation(data []byte) uint16 {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 1
	}
	for pos := 12; pos+8 <= len(data); {
		name := string(data[pos : pos+4])
		size := uint64(binary.LittleEndian.Uint32(data[pos+4:]))
		pos += 8
		if size > uint64(len(data)-pos) {
			break
		}
		if name == "EXIF" {
			body := data[pos : pos+int(size)]
			return exifOrientation(bytes.TrimPrefix(body, []byte("Exif\x00\x00")))
		}
		pos += int(size + size%2)
	}
	return 1
}

// jpegOrientation reads the EXIF IFD0 orientation tag without decoding pixels.
func jpegOrientation(data []byte) uint16 {
	if len(data) < 2 || data[0] != 0xff || data[1] != 0xd8 {
		return 1
	}
	for pos := 2; pos+3 < len(data) && data[pos] == 0xff; {
		pos++
		for pos < len(data) && data[pos] == 0xff {
			pos++
		}
		if pos+2 >= len(data) || data[pos] == 0xda || data[pos] == 0xd9 {
			break
		}
		marker := data[pos]
		pos++
		size := int(binary.BigEndian.Uint16(data[pos:]))
		if size < 2 || size > len(data)-pos {
			break
		}
		body := data[pos+2 : pos+size]
		if marker == 0xe1 && bytes.HasPrefix(body, []byte("Exif\x00\x00")) {
			return exifOrientation(body[6:])
		}
		pos += size
	}
	return 1
}

func exifOrientation(tiff []byte) uint16 {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	offset := int(order.Uint32(tiff[4:]))
	if order.Uint16(tiff[2:]) != 42 || offset < 8 || offset > len(tiff)-2 {
		return 1
	}
	count := int(order.Uint16(tiff[offset:]))
	for pos := offset + 2; count > 0 && pos+12 <= len(tiff); pos, count = pos+12, count-1 {
		entry := tiff[pos : pos+12]
		if order.Uint16(entry) == 0x0112 && order.Uint16(entry[2:]) == 3 && order.Uint32(entry[4:]) == 1 {
			if orientation := order.Uint16(entry[8:]); orientation >= 1 && orientation <= 8 {
				return orientation
			}
			break
		}
	}
	return 1
}

func orientedCover(src image.Image, orientation uint16) image.Image {
	if orientation <= 1 || orientation > 8 {
		return src
	}
	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	dstW, dstH := w, h
	if orientation >= 5 {
		dstW, dstH = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := range dstH {
		for x := range dstW {
			sx, sy := x, y
			switch orientation {
			case 2:
				sx = w - 1 - x
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sy = h - 1 - y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			dst.Set(x, y, src.At(bounds.Min.X+sx, bounds.Min.Y+sy))
		}
	}
	return dst
}

func prepareJPEGCover(data []byte) ([]byte, error) {
	src, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ErrInvalidCover
	}
	orientation := jpegOrientation(data)
	if orientation == 1 {
		return data, nil
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, orientedCover(src, orientation), &jpeg.Options{Quality: 90}); err != nil {
		return nil, ErrInvalidCover
	}
	return out.Bytes(), nil
}
