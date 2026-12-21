package main

import (
	"image/color"
	"image/png"
	"log"
	"os"
)

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: e2e-vod-color <cropped seek bar PNG>")
	}
	file, err := os.Open(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	defer file.Close()
	img, err := png.Decode(file)
	if err != nil {
		log.Fatal(err)
	}
	b := img.Bounds()
	// The paused VOD was scrubbed past 75%, so the center is in the filled track.
	got := color.NRGBAModel.Convert(img.At(b.Min.X+b.Dx()/2, b.Min.Y+b.Dy()/2)).(color.NRGBA)
	if want := (color.NRGBA{R: 233, G: 85, B: 194, A: 255}); got != want {
		log.Fatalf("seek track center: got #%02x%02x%02x, want Streamplace Pink (#e955c2)", got.R, got.G, got.B)
	}
}
