package modbuslib

import "testing"

func BenchmarkDecodeBytes(b *testing.B) {
	raw2 := []byte{0x01, 0x2C}
	raw4 := []byte{0x41, 0xC8, 0x00, 0x00}
	raw8 := []byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x86, 0xA0}
	b.Run("int16_AB", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := DecodeBytes(raw2, "AB", false, false); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("float32_ABCD", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := DecodeBytes(raw4, "ABCD", false, true); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("int64_ABCDEFGH", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := DecodeBytes(raw8, "ABCDEFGH", false, false); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkEncodeBytes(b *testing.B) {
	b.Run("int16_AB", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := EncodeBytes(int16(300), "AB", false, false, 2); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("float32_ABCD", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := EncodeBytes(float32(25.0), "ABCD", false, true, 4); err != nil {
				b.Fatal(err)
			}
		}
	})
}
