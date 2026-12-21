// The item's label on its page, for the screen: a 50 x 15 mm label laid out
// like niimbot's "Packed" style (QR code left, birthday under it, name, rule,
// description), set in this site's own fonts rather than the printer's.
//
// Two layers: a canvas with the whole label, QR code included (the picture
// "Download label" saves), and on top of its QR code the QR image itself
// (/admin/qr/<slug>), placed so its modules lie exactly over the drawn ones
// and clipped to them, so it can be saved or scanned on its own.
(function () {
    'use strict';

    // Label geometry in mm, from the Packed style (B21 sticker, 8 dots a mm).
    var W = 50, H = 15;
    var QR = { x: 1.5, y: 1.75, size: 9.375 };
    var COL = 11.875, COL_END = 48.5;           // text column with a QR code
    var NAME = { top: 1.4, bottom: 6.6, max: 4, min: 1.9, lines: 2 };
    var NAME_TALL = { top: 1.75, bottom: 11.25, max: 4, min: 2.5, lines: 2 };
    var RULE_Y = 6.75;
    var NOTE = { top: 7.1, bottom: 13.6, max: 1.6, min: 1.15, lines: 4 };
    var DATE = { y: 12.55, size: 1.25 };
    var FONT_NAME = '700 {s}px "Bricolage Grotesque", "Noto Sans SC", "PingFang SC", system-ui, sans-serif';
    var FONT_NOTE = '400 {s}px "IBM Plex Sans", "Noto Sans SC", "PingFang SC", system-ui, sans-serif';
    var FONT_DATE = '500 {s}px "IBM Plex Mono", ui-monospace, monospace';

    function font(pattern, px) { return pattern.replace('{s}', px.toFixed(2)); }

    // Words broken into at most `lines` lines of `width`; null when they do not fit.
    // CJK text has no spaces, so it is broken between characters.
    function wrap(ctx, text, width, lines) {
        var words = /\s/.test(text) ? text.split(/\s+/) : Array.from(text);
        var joiner = /\s/.test(text) ? ' ' : '';
        var out = [], line = '';
        for (var i = 0; i < words.length; i++) {
            var next = line ? line + joiner + words[i] : words[i];
            if (ctx.measureText(next).width <= width) { line = next; continue; }
            if (!line || ctx.measureText(words[i]).width > width) {
                // a word wider than the line: break it between characters
                var chars = Array.from(words[i]); var part = line ? line + joiner : '';
                for (var c = 0; c < chars.length; c++) {
                    if (ctx.measureText(part + chars[c]).width > width && part.trim()) { out.push(part); part = ''; }
                    part += chars[c];
                }
                line = part;
            } else {
                out.push(line); line = words[i];
            }
            if (out.length > lines) return null;
        }
        if (line) out.push(line);
        return out.length <= lines ? out : null;
    }

    // The largest size from max down to min (in mm) at which the text fits;
    // at min, the last line is cut with an ellipsis.
    function fit(ctx, text, pattern, box, width, scale) {
        var lines = box.lines || 1;
        for (var mm = box.max; mm >= box.min - 1e-6; mm -= 0.05) {
            var px = mm * scale, lead = mm * 1.18 * scale;
            ctx.font = font(pattern, px);
            var got = wrap(ctx, text, width, Math.min(lines, Math.floor((box.bottom - box.top) * scale / lead)));
            if (got) return { lines: got, px: px, lead: lead };
        }
        var px2 = box.min * scale, lead2 = box.min * 1.18 * scale;
        ctx.font = font(pattern, px2);
        var room = Math.max(1, Math.min(lines, Math.floor((box.bottom - box.top) * scale / lead2)));
        var all = wrap(ctx, text, width, 999) || [text];
        var cut = all.slice(0, room);
        var last = cut[cut.length - 1] + '…';
        while (last.length > 1 && ctx.measureText(last).width > width) last = last.slice(0, -2) + '…';
        cut[cut.length - 1] = last;
        return { lines: cut, px: px2, lead: lead2 };
    }

    function block(ctx, set, x, top, bottom, scale, middle) {
        var height = set.lines.length * set.lead;
        var y = middle ? top * scale + ((bottom - top) * scale - height) / 2 : top * scale;
        ctx.textBaseline = 'alphabetic';
        set.lines.forEach(function (line, i) {
            ctx.fillText(line, x * scale, y + i * set.lead + set.px * 0.92);
        });
    }

    // Where the QR image's modules are: the box of its dark pixels.
    function modulesOf(img) {
        var c = document.createElement('canvas');
        c.width = img.naturalWidth; c.height = img.naturalHeight;
        var g = c.getContext('2d');
        g.drawImage(img, 0, 0);
        var d = g.getImageData(0, 0, c.width, c.height).data;
        var x0 = c.width, y0 = c.height, x1 = -1, y1 = -1;
        for (var y = 0; y < c.height; y++) {
            for (var x = 0; x < c.width; x++) {
                if (d[(y * c.width + x) * 4] < 128) {
                    if (x < x0) x0 = x; if (x > x1) x1 = x;
                    if (y < y0) y0 = y; if (y > y1) y1 = y;
                }
            }
        }
        return x1 < 0 ? null : { x: x0, y: y0, w: x1 - x0 + 1, h: y1 - y0 + 1, iw: c.width, ih: c.height };
    }

    // Draws the label at `scale` px per mm onto ctx.
    function draw(ctx, data, qr, scale) {
        ctx.fillStyle = '#fff';
        ctx.fillRect(0, 0, W * scale, H * scale);
        ctx.fillStyle = '#111';
        var hasQR = !!(qr && qr.box);
        var x = hasQR ? COL : 1.5, width = ((hasQR ? COL_END : 48.5) - x) * scale;
        if (hasQR) {
            ctx.imageSmoothingEnabled = false;
            ctx.drawImage(qr.img, qr.box.x, qr.box.y, qr.box.w, qr.box.h,
                QR.x * scale, QR.y * scale, QR.size * scale, QR.size * scale);
            if (data.birthday) {
                ctx.font = font(FONT_DATE, DATE.size * scale);
                ctx.textAlign = 'center';
                ctx.fillText(data.birthday, (QR.x + QR.size / 2) * scale, (DATE.y + DATE.size) * scale);
                ctx.textAlign = 'left';
            }
        } else if (data.birthday) {
            ctx.font = font(FONT_DATE, DATE.size * scale);
            ctx.textAlign = 'right';
            ctx.fillText(data.birthday, 48.5 * scale, (1.5 + DATE.size) * scale);
            ctx.textAlign = 'left';
            width -= 9 * scale;
        }
        if (data.note) {
            var name = fit(ctx, data.name, FONT_NAME, NAME, width, scale);
            ctx.font = font(FONT_NAME, name.px);
            block(ctx, name, x, NAME.top, NAME.bottom, scale, true);
            ctx.fillRect(x * scale, RULE_Y * scale, ((hasQR ? COL_END : 48.5) - x) * scale, Math.max(1, 0.15 * scale));
            var note = fit(ctx, data.note, FONT_NOTE, NOTE, ((hasQR ? COL_END : 48.5) - x) * scale, scale);
            ctx.font = font(FONT_NOTE, note.px);
            block(ctx, note, x, NOTE.top, NOTE.bottom, scale, false);
        } else {
            var tall = fit(ctx, data.name, FONT_NAME, NAME_TALL, width, scale);
            ctx.font = font(FONT_NAME, tall.px);
            block(ctx, tall, x, NAME_TALL.top, NAME_TALL.bottom, scale, true);
        }
    }

    function setUp(face) {
        var canvas = face.querySelector('canvas');
        var overlay = face.querySelector('[data-label-qr]');
        var download = document.querySelector('[data-label-download="' + face.id + '"]');
        var tidy = function (v) { return (v || '').replace(/\s+/g, ' ').trim(); };
        var data = { name: tidy(face.dataset.name), note: tidy(face.dataset.note), birthday: tidy(face.dataset.birthday) };
        var qr = null;

        function render() {
            var css = face.clientWidth;
            if (!css) return;
            var ratio = window.devicePixelRatio || 1;
            canvas.width = Math.round(css * ratio);
            canvas.height = Math.round(css * ratio * H / W);
            draw(canvas.getContext('2d'), data, qr, canvas.width / W);
        }

        // The top layer: the QR image scaled so its modules are QR.size mm
        // wide, moved so they sit on the drawn ones, clipped to them.
        function placeOverlay() {
            var b = qr.box;
            var k = (QR.size / W) / (b.w / b.iw);       // image width as a share of the label width
            var s = overlay.style;
            s.width = (k * 100) + '%';
            s.left = ((QR.x / W) - k * (b.x / b.iw)) * 100 + '%';
            s.top = ((QR.y / H) - k * (W / H) * (b.y / b.ih)) * 100 + '%';
            var inset = function (v) { return (v * 100).toFixed(3) + '%'; };
            s.clipPath = 'inset(' + inset(b.y / b.ih) + ' ' + inset(1 - (b.x + b.w) / b.iw) + ' ' +
                inset(1 - (b.y + b.h) / b.ih) + ' ' + inset(b.x / b.iw) + ')';
            overlay.hidden = false;
        }

        var ready = document.fonts && document.fonts.load
            ? Promise.all([document.fonts.load(font(FONT_NAME, 20)), document.fonts.load(font(FONT_NOTE, 12)),
                document.fonts.load(font(FONT_DATE, 12))]).catch(function () {})
            : Promise.resolve();
        var qrReady = new Promise(function (resolve) {
            if (!overlay) return resolve();
            function loaded() {
                var box = modulesOf(overlay);
                if (box) { qr = { img: overlay, box: box }; placeOverlay(); }
                resolve();
            }
            if (overlay.complete && overlay.naturalWidth) loaded();
            else { overlay.addEventListener('load', loaded); overlay.addEventListener('error', function () { resolve(); }); }
        });
        Promise.all([ready, qrReady]).then(function () {
            render();
            if (window.ResizeObserver) new ResizeObserver(render).observe(face);
        });

        if (download) {
            download.addEventListener('click', function () {
                var big = document.createElement('canvas');
                big.width = W * 24; big.height = H * 24;   // about 600 dpi
                draw(big.getContext('2d'), data, qr, 24);
                big.toBlob(function (blob) {
                    var a = document.createElement('a');
                    a.href = URL.createObjectURL(blob);
                    a.download = (data.name || 'label').replace(/[\\/:*?"<>|]+/g, '_') + '_label.png';
                    document.body.appendChild(a); a.click(); a.remove();
                    setTimeout(function () { URL.revokeObjectURL(a.href); }, 1000);
                }, 'image/png');
            });
        }
    }

    Array.prototype.forEach.call(document.querySelectorAll('[data-label-face]'), setUp);
})();
