# Analisis evaluasi Tahap 5.6 (dilaporkan apa adanya)

> Seluruh data SINTETIS. Temuan adalah bahan peninjauan petugas, bukan
> keputusan klaim. Angka lengkap: [`summary.md`](summary.md).

## Status set uji

- **utama** dan **holdout** (pertama): set pengembangan.
- **holdout2: SUDAH DILIHAT, bukan uji independen.** Rincian hasilnya
  dianalisis setelah Tahap 5.5 ([`analisis-tahap-5.5.md`](analisis-tahap-5.5.md))
  dan menjadi dasar dua perubahan di tahap ini. Kenaikan angka holdout2 di
  bawah **bukan** bukti generalisasi; ukuran yang jujur menunggu holdout3
  (disediakan terpisah, belum dijalankan).
- Tidak ada label khas holdout2 yang ditambahkan ke `labels.json`; tidak
  ada set uji baru yang dibuat di sesi ini; `expected.json` tidak diubah.

## Perubahan

1. `extracted_fields.status_reason` membedakan **label tidak ditemukan**
   dari **label ditemukan tetapi nilai kosong** (plus `page_unreadable`,
   `value_format_invalid`, `low_confidence`, `value_from_other_line`).
   `MISSING_FIELD` v3 hanya untuk label ditemukan + nilai kosong; label tidak
   ditemukan → `NEEDS_MANUAL_VERIFICATION` ("field tidak dapat ditemukan
   otomatis").
2. Nilai yang diambil dari **baris lain** (label di atas nilai) menjadi
   `uncertain` kecuali formatnya menguatkan (polis terstruktur, NIK,
   tanggal valid, nominal Rp/pemisah ribuan). Nama lintas baris selalu
   `uncertain`.
3. Perbaikan bug yang ditemukan test: perbandingan nama/polis kini hanya
   "pasti" bila status `found` **dan** confidence ≥ 85. Sebelumnya nilai
   `uncertain` dengan confidence kata tinggi bisa menjadi mismatch.

## Hasil (mode standar; mode scan identik)

| Set | Tahap | Akurasi field | Precision | Recall | Precision substantif | NMV / temuan | Rata-rata/dok |
|---|---|---:|---:|---:|---:|---:|---:|
| utama | 5.5 → 5.6 | 100% → 100% | 100% → 100% | 100% → 100% | 100% → 100% | 2/7 → 2/7 | 0,28 → 0,35 s |
| holdout | 5.5 → 5.6 | 84% → 84% | 54,5% → 54,5% | 85,7% → 85,7% | 100% → 100% | 10/16 → 10/16 | 2,5 → 3,1 s |
| holdout2 (sudah dilihat) | 5.5 → 5.6 | 33,3% → 33,3% | 35,3% → **50,0%** | 85,7% → **100%** | 38,5% → **85,7%** | 6/42 → **31/39** | 6,9 → 8,1 s |

Waktu dipengaruhi beban mesin saat eval; Tahap 5.6 tidak menambah
langkah OCR.

## Bacaan jujur

- **Sumber kenaikan holdout2**: 7 FP `MISSING_FIELD` (label tidak dikenal)
  hilang karena kini menjadi `NEEDS_MANUAL_VERIFICATION`. Ini memindahkan
  ketidakpastian ke petugas, bukan memecahkannya: **31 dari 39 temuan**
  adalah verifikasi manual (sebelumnya 6 dari 42). Precision semua kode
  (50%) jauh di bawah precision substantif (85,7%) karena NMV pada dokumen
  yang menurut ground truth bersih dihitung FP.
- **Masih ada mismatch yakin yang salah (g05, formulir dua kolom).** Label
  berpasangan dengan **label kolom sebelahnya di baris yang sama**
  ("Nama Pemohon   Tgl Kejadian" → nama terbaca "Tgi Kejadian"; nomor polis
  terbaca "RUMAHSAKIT"), bukan dari baris lain, sehingga aturan lintas baris
  tidak berlaku. Akibatnya `POLICY_MISMATCH` FP, dan `NAME_MISMATCH` pada
  skenario gb terhitung TP **dengan alasan yang salah** (nilai yang
  dibandingkan bukan nama).
- **Tanggal valid sebagai format penguat bisa menyesatkan**: pada g01 tanggal
  kejadian terbaca dari baris "Tgl Pulang" (format tanggal valid, nilai
  salah). Akurasi field tidak naik; jumlah field salah naik 3 → 4.
- `DATE_INCONSISTENCY` kini terdeteksi (recall 100%), tetapi dari nilai
  tanggal yang sebagian lintas baris; tanpa holdout3 belum dapat dinilai
  apakah ini kebetulan.

## Usulan berikutnya (ukur dengan holdout3)

- Tolak nilai yang sendiri adalah label yang dikenal (atau mirip label),
  dan nilai polis tanpa digit, sebagai penjaga pasangan sebaris pada tata
  letak dua kolom.
- Format tanggal hanya menguatkan bila label yang berdekatan tidak juga
  label tanggal lain (mis. "Tgl Pulang" vs "Tgl Kejadian").
- Pantau beban `NEEDS_MANUAL_VERIFICATION` per klaim; pertimbangkan
  pengelompokan NMV per dokumen di UI agar tidak membanjiri petugas.
