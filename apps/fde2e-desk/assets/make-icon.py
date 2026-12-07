#!/usr/bin/env python3
"""生成 fde2e desk 的应用图标（可复现）。

设计：深色圆角方块 + 白色屏幕轮廓 + 光标箭头，表达"远程接管一块屏幕"。
运行：python3 assets/make-icon.py  -> assets/icon.png / assets/icon.icns
"""

import os
import subprocess
import tempfile

from PIL import Image, ImageDraw

SIZE = 1024
PAD = 100
RADIUS = 208
BG = (17, 17, 17)
INK = (250, 250, 250)


def rounded_mask(size, radius):
    mask = Image.new("L", (size, size), 0)
    ImageDraw.Draw(mask).rounded_rectangle(
        [(PAD, PAD), (size - PAD, size - PAD)], radius=radius, fill=255
    )
    return mask


def build():
    canvas = Image.new("RGBA", (SIZE, SIZE), (0, 0, 0, 0))
    plate = Image.new("RGBA", (SIZE, SIZE), BG + (255,))
    canvas.paste(plate, (0, 0), rounded_mask(SIZE, RADIUS))

    draw = ImageDraw.Draw(canvas)
    # 屏幕：圆角矩形轮廓
    left, top, right, bottom = 268, 300, 756, 596
    draw.rounded_rectangle(
        [left, top, right, bottom], radius=44, outline=INK + (255,), width=26
    )
    # 底座
    draw.rounded_rectangle([446, 620, 578, 646], radius=13, fill=INK + (255,))
    draw.rounded_rectangle([396, 664, 628, 690], radius=13, fill=INK + (255,))
    # 光标箭头（右下角，指向屏幕）
    cursor = [
        (600, 520),
        (600, 700),
        (648, 654),
        (686, 742),
        (724, 724),
        (686, 638),
        (752, 638),
    ]
    draw.polygon(cursor, fill=INK + (255,))
    return canvas


def main():
    here = os.path.dirname(os.path.abspath(__file__))
    png = os.path.join(here, "icon.png")
    icon = build()
    icon.save(png)

    iconset = tempfile.mkdtemp(suffix=".iconset")
    for base in (16, 32, 128, 256, 512):
        icon.resize((base, base), Image.LANCZOS).save(
            os.path.join(iconset, "icon_%dx%d.png" % (base, base))
        )
        icon.resize((base * 2, base * 2), Image.LANCZOS).save(
            os.path.join(iconset, "icon_%dx%d@2x.png" % (base, base))
        )
    subprocess.run(
        ["iconutil", "-c", "icns", iconset, "-o", os.path.join(here, "icon.icns")],
        check=True,
    )
    print("wrote", png, "and icon.icns")


if __name__ == "__main__":
    main()
