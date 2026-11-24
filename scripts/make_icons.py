#!/usr/bin/env python3
"""Render the Task Crumb PNG icons (same geometry as static/icons/icon.svg).

Usage: python3 scripts/make_icons.py <output_dir>
Needs Pillow (python3-pil on Ubuntu). The generated PNGs are bundled with the app.
"""
import sys
from pathlib import Path

from PIL import Image, ImageDraw

BG = (18, 21, 27, 255)
AMBER = (251, 191, 36, 255)
CRUMBS = (
    [(122, 233), (174, 157), (264, 142), (280, 192), (325, 206), (347, 263),
     (321, 337), (254, 371), (174, 350), (121, 293)],
    [(313, 137), (357, 124), (376, 163), (346, 187), (312, 176)],
    [(379, 223), (412, 215), (426, 248), (400, 274), (372, 254)],
)
DOTS = ((190, 225, 12), (269, 252, 15), (213, 303, 13))
SS = 4  # supersampling factor


def render(size: int, maskable: bool = False) -> Image.Image:
    w = 512 * SS
    scale = 0.8 if maskable else 1.0  # maskable icons keep content inside the 80% safe zone

    def tx(x, y):
        return ((256 + (x - 256) * scale) * SS, (256 + (y - 256) * scale) * SS)

    img = Image.new("RGBA", (w, w), (0, 0, 0, 0))
    d = ImageDraw.Draw(img)
    if maskable:
        d.rectangle([0, 0, w, w], fill=BG)
    else:
        d.rounded_rectangle([0, 0, w - 1, w - 1], radius=112 * SS, fill=BG)

    for crumb in CRUMBS:
        d.polygon([tx(x, y) for x, y in crumb], fill=AMBER)
    for x, y, radius in DOTS:
        d.ellipse([tx(x - radius, y - radius), tx(x + radius, y + radius)], fill=BG)
    return img.resize((size, size), Image.LANCZOS)


def main() -> int:
    out = Path(sys.argv[1] if len(sys.argv) > 1 else "static/icons")
    out.mkdir(parents=True, exist_ok=True)
    for size in (48, 128, 192, 256, 512):
        render(size).save(out / f"icon-{size}.png")
    render(512, maskable=True).save(out / "icon-maskable-512.png")
    print(f"icons written to {out}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
