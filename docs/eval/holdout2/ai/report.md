# Evaluasi ringkasan AI — dataset holdout2

> SELURUH DATA SINTETIS. Ringkasan AI adalah bahan bantu petugas, bukan keputusan klaim. Payload ke model dipseudonimkan; teks keluaran model tidak ditulis ke laporan ini.

- Dibuat: 2026-12-21T09:36:58Z
- Model: `claude-opus-5-5` · prompt `ai-v2`

## Butir yang harus dicek petugas per klaim

Skenario bertemuan: 7 · total butir 39 → 27 · rata-rata per klaim 5.6 → 3.9 · maksimum 8 → 5. "Sebelum" = setiap temuan open satu butir; "sesudah" = temuan konkret + satu butir per dokumen untuk verifikasi manual. Payload model mengikuti bentuk "sesudah".

| Skenario | Temuan open | Sebelum | Sesudah | Dikirim ke model (temuan konkret / kelompok dokumen) |
|---|---:|---:|---:|---|
| ga · Set lengkap (foto HP, resolusi rendah, scan 2 halaman, latar warna) | 5 | 5 | 3 | 0 / 3 |
| gb · Formulir dua kolom, nama bergelar dan disingkat | 6 | 6 | 5 | 2 / 3 |
| gc · Tanggal bukti bayar sebelum tanggal kejadian | 6 | 6 | 4 | 1 / 3 |
| gd · Nama pasien di resume medis berbeda | 6 | 6 | 4 | 1 / 3 |
| ge · Nomor polis formulir tabel berbeda | 4 | 4 | 3 | 1 / 2 |
| gf · Identitas gelap dan buram | 8 | 8 | 5 | 1 / 4 |
| gg · Hanya identitas dan bukti bayar | 4 | 4 | 3 | 2 / 1 |

**Model tidak dijalankan:** ANTHROPIC_API_KEY tidak diisi; evaluasi model sungguhan tidak dijalankan. Validator, pseudonimisasi, dan alur penyimpanan diuji dengan model palsu di `go test`; kualitas keluaran model sungguhan belum terukur.
