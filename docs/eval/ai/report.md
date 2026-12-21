# Evaluasi ringkasan AI — dataset utama

> SELURUH DATA SINTETIS. Ringkasan AI adalah bahan bantu petugas, bukan keputusan klaim. Payload ke model dipseudonimkan; teks keluaran model tidak ditulis ke laporan ini.

- Dibuat: 2026-12-21T09:35:03Z
- Model: `claude-opus-5-5` · prompt `ai-v2`

## Butir yang harus dicek petugas per klaim

Skenario bertemuan: 5 · total butir 7 → 6 · rata-rata per klaim 1.4 → 1.2 · maksimum 3 → 2. "Sebelum" = setiap temuan open satu butir; "sesudah" = temuan konkret + satu butir per dokumen untuk verifikasi manual. Payload model mengikuti bentuk "sesudah".

| Skenario | Temuan open | Sebelum | Sesudah | Dikirim ke model (temuan konkret / kelompok dokumen) |
|---|---:|---:|---:|---|
| b · Nama di formulir berbeda dengan identitas | 1 | 1 | 1 | 1 / 0 |
| c · Nomor polis di formulir berbeda dengan data klaim | 1 | 1 | 1 | 1 / 0 |
| d · Gambar identitas sengaja buram | 3 | 3 | 2 | 1 / 1 |
| e · Tanggal kuitansi sebelum tanggal kejadian | 1 | 1 | 1 | 1 / 0 |
| f · Kuitansi belum diunggah | 1 | 1 | 1 | 1 / 0 |

**Model tidak dijalankan:** ANTHROPIC_API_KEY tidak diisi; evaluasi model sungguhan tidak dijalankan. Validator, pseudonimisasi, dan alur penyimpanan diuji dengan model palsu di `go test`; kualitas keluaran model sungguhan belum terukur.
