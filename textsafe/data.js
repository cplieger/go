window.BENCHMARK_DATA = {
  "lastUpdate": 1797386870785,
  "repoUrl": "https://github.com/cplieger/ci",
  "entries": {
    "Benchmark": [
      {
        "commit": {
          "author": {
            "name": "tribble-trouble[bot]",
            "username": "tribble-trouble[bot]",
            "email": "338123824+tribble-trouble[bot]@users.noreply.github.com"
          },
          "committer": {
            "name": "GitHub",
            "username": "web-flow",
            "email": "noreply@github.com"
          },
          "id": "1a1cd0abda34b43c32b00ff977c7f8297d4c72e3",
          "message": "chore(deps): update cplieger/ci digest to 3b145f1 (#1156)\n\nCo-authored-by: tribble-trouble[bot] <338123824+tribble-trouble[bot]@users.noreply.github.com>",
          "timestamp": "2026-11-17T23:23:06Z",
          "url": "https://github.com/cplieger/ci/commit/1a1cd0abda34b43c32b00ff977c7f8297d4c72e3"
        },
        "date": 1794959651404,
        "tool": "customSmallerIsBetter",
        "benches": [
          {
            "name": "BenchmarkAggregate/join_then_capped - B/op",
            "value": 624,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/join_then_capped - allocs/op",
            "value": 3,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/join_then_capped",
            "value": 1125,
            "range": "± 1.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming - B/op",
            "value": 624,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming - allocs/op",
            "value": 3,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming",
            "value": 1092.5,
            "range": "± 2.0",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes - B/op",
            "value": 0,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes - allocs/op",
            "value": 0,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes",
            "value": 2.8515,
            "range": "± 0.003",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted - B/op",
            "value": 0,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted - allocs/op",
            "value": 0,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted",
            "value": 11434,
            "range": "± 86.0",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256 - B/op",
            "value": 0,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256 - allocs/op",
            "value": 0,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256",
            "value": 722.6,
            "range": "± 3.15",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096 - B/op",
            "value": 0,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096 - allocs/op",
            "value": 0,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096",
            "value": 11386,
            "range": "± 83.0",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536 - B/op",
            "value": 0,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536 - allocs/op",
            "value": 0,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536",
            "value": 182301,
            "range": "± 1937.0",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096 - B/op",
            "value": 0,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096 - allocs/op",
            "value": 0,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096",
            "value": 7716,
            "range": "± 7.0",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096 - B/op",
            "value": 11392,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096 - allocs/op",
            "value": 2,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096",
            "value": 19755.5,
            "range": "± 47.0",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096 - B/op",
            "value": 4864,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096 - allocs/op",
            "value": 1,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096",
            "value": 10950.5,
            "range": "± 26.0",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536 - B/op",
            "value": 73728,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536 - allocs/op",
            "value": 1,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536",
            "value": 177799,
            "range": "± 439.0",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096 - B/op",
            "value": 4864,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096 - allocs/op",
            "value": 1,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096",
            "value": 11733,
            "range": "± 56.0",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded - B/op",
            "value": 208,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded - allocs/op",
            "value": 1,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded",
            "value": 11339.5,
            "range": "± 24.0",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576 - B/op",
            "value": 368,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576 - allocs/op",
            "value": 4,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576",
            "value": 526.85,
            "range": "± 1.3",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096 - B/op",
            "value": 368,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096 - allocs/op",
            "value": 4,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096",
            "value": 515,
            "range": "± 2.7",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576 - B/op",
            "value": 4046913,
            "range": "± 1.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576 - allocs/op",
            "value": 4,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576",
            "value": 5576803,
            "range": "± 57364.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096 - B/op",
            "value": 11456,
            "range": "± 0.0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096 - allocs/op",
            "value": 3,
            "range": "± 0.0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096",
            "value": 19866.5,
            "range": "± 77.0",
            "unit": "ns/op",
            "extra": "10 samples, median"
          }
        ]
      },
      {
        "commit": {
          "author": {
            "name": "tribble-trouble[bot]",
            "username": "tribble-trouble[bot]",
            "email": "338123824+tribble-trouble[bot]@users.noreply.github.com"
          },
          "committer": {
            "name": "GitHub",
            "username": "web-flow",
            "email": "noreply@github.com"
          },
          "id": "ffe0c379531d93c9ae4762a7e252319d0435b4a0",
          "message": "chore(sync): synced file(s) with cplieger/ci (#413)\n\nCo-authored-by: tribble-trouble[bot] <338123824+tribble-trouble[bot]@users.noreply.github.com>",
          "timestamp": "2026-11-24T20:15:46Z",
          "url": "https://github.com/cplieger/go/commit/ffe0c379531d93c9ae4762a7e252319d0435b4a0"
        },
        "date": 1795561868536,
        "tool": "customSmallerIsBetter",
        "benches": [
          {
            "name": "BenchmarkAggregate/join_then_capped - B/op",
            "value": 624,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/join_then_capped - allocs/op",
            "value": 3,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/join_then_capped",
            "value": 1448,
            "range": "± 11",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming - B/op",
            "value": 624,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming - allocs/op",
            "value": 3,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming",
            "value": 1461,
            "range": "± 3",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes",
            "value": 5.295,
            "range": "± 0.0135",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted",
            "value": 13031,
            "range": "± 67",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256",
            "value": 824.55,
            "range": "± 5.15",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096",
            "value": 13055,
            "range": "± 137",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536",
            "value": 208165,
            "range": "± 3278",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096",
            "value": 9803.5,
            "range": "± 487",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096 - B/op",
            "value": 11392,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096 - allocs/op",
            "value": 2,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096",
            "value": 26538.5,
            "range": "± 153.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096 - B/op",
            "value": 4864,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096 - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096",
            "value": 14528,
            "range": "± 51.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536 - B/op",
            "value": 73728,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536 - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536",
            "value": 232063.5,
            "range": "± 1500",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096 - B/op",
            "value": 4864,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096 - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096",
            "value": 13864.5,
            "range": "± 151.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded - B/op",
            "value": 208,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded",
            "value": 13165,
            "range": "± 121",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576 - B/op",
            "value": 368,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576 - allocs/op",
            "value": 4,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576",
            "value": 682.7,
            "range": "± 14.95",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096 - B/op",
            "value": 368,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096 - allocs/op",
            "value": 4,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096",
            "value": 670.65,
            "range": "± 2.45",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576 - B/op",
            "value": 4046918.5,
            "range": "± 3",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576 - allocs/op",
            "value": 4,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576",
            "value": 7913940.5,
            "range": "± 68367.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096 - B/op",
            "value": 11456,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096 - allocs/op",
            "value": 3,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096",
            "value": 26887,
            "range": "± 232",
            "unit": "ns/op",
            "extra": "10 samples, median"
          }
        ]
      },
      {
        "commit": {
          "author": {
            "name": "tribble-trouble[bot]",
            "username": "tribble-trouble[bot]",
            "email": "338123824+tribble-trouble[bot]@users.noreply.github.com"
          },
          "committer": {
            "name": "GitHub",
            "username": "web-flow",
            "email": "noreply@github.com"
          },
          "id": "ff5deed621ed91026f663672146c60db4a89c484",
          "message": "chore(sync): synced file(s) with cplieger/ci (#480)\n\nCo-authored-by: tribble-trouble[bot] <338123824+tribble-trouble[bot]@users.noreply.github.com>",
          "timestamp": "2026-12-01T20:16:28Z",
          "url": "https://github.com/cplieger/go/commit/ff5deed621ed91026f663672146c60db4a89c484"
        },
        "date": 1796166814531,
        "tool": "customSmallerIsBetter",
        "benches": [
          {
            "name": "BenchmarkAggregate/join_then_capped - B/op",
            "value": 624,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/join_then_capped - allocs/op",
            "value": 3,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/join_then_capped",
            "value": 1117.5,
            "range": "± 5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming - B/op",
            "value": 624,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming - allocs/op",
            "value": 3,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming",
            "value": 1083.5,
            "range": "± 6",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes",
            "value": 2.866,
            "range": "± 0.008",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted",
            "value": 11385,
            "range": "± 64",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256",
            "value": 724.15,
            "range": "± 3.1",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096",
            "value": 11385,
            "range": "± 77",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536",
            "value": 180826,
            "range": "± 924",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096",
            "value": 7754,
            "range": "± 37.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096 - B/op",
            "value": 11392,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096 - allocs/op",
            "value": 2,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096",
            "value": 19807,
            "range": "± 58",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096 - B/op",
            "value": 4864,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096 - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096",
            "value": 10875.5,
            "range": "± 20.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536 - B/op",
            "value": 73728,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536 - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536",
            "value": 174439,
            "range": "± 464.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096 - B/op",
            "value": 4864,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096 - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096",
            "value": 11673,
            "range": "± 16.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded - B/op",
            "value": 208,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded",
            "value": 11347.5,
            "range": "± 44",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576 - B/op",
            "value": 368,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576 - allocs/op",
            "value": 4,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576",
            "value": 521.05,
            "range": "± 1.45",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096 - B/op",
            "value": 368,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096 - allocs/op",
            "value": 4,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096",
            "value": 512.1,
            "range": "± 1.4",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576 - B/op",
            "value": 4046912.5,
            "range": "± 1",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576 - allocs/op",
            "value": 4,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576",
            "value": 5292883.5,
            "range": "± 68766",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096 - B/op",
            "value": 11456,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096 - allocs/op",
            "value": 3,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096",
            "value": 19906,
            "range": "± 26",
            "unit": "ns/op",
            "extra": "10 samples, median"
          }
        ]
      },
      {
        "commit": {
          "author": {
            "name": "Christopher Plieger",
            "username": "cplieger",
            "email": "917744+cplieger@users.noreply.github.com"
          },
          "committer": {
            "name": "GitHub",
            "username": "web-flow",
            "email": "noreply@github.com"
          },
          "id": "5bdacb51031b9d94c1f4e6294356df468b73a698",
          "message": "fix(promote): carry each module path refusal's code into the plan (#1344)\n\nfix(promote): carry each module path refusal's code into the plan\n\n## What changed\n\n`ModuleUnnumberableError` now carries the `unnumberable_code` that compute.sh writes beside `unnumberable`. Every lane `release_plan` returns gains a `refused_code` field: `''` for a lane that is not refused, `declared_refusal_code` for a declared-major refusal, and the error's code for a lane or root nobody can number. `refused` is unchanged, so no existing reader breaks.\n\n## Why\n\nThe module path refusals already have stable codes (`docs/workflows.md`, \"Module path refusal codes\"), but the release plan only passed on the sentence. A reader of the plan that wants to act on the refusal kind had to parse the prose, which is what the codes exist to replace.\n\n## A refusal without its code\n\nA refusal that arrives without its code, or with an empty one, fails the plan with a `GhError` naming the field. That is the same error `release_plan` already raises for a tool output that lacks a field. No code is invented and no empty code is passed on.\n\nReason: compute.sh writes each code in the same write as its sentence (`unnumberable` with `unnumberable_code`, `declared_refusal` with `declared_refusal_code`), and `docs/workflows.md` gives every refusal a code. A sentence without its code therefore means a compute.sh that breaks that contract (a version skew or a parser defect), not a lane condition. The missing-code error is a plain `GhError`, not `ModuleUnnumberableError`, so it fails the whole plan instead of being read as one lane's result. A declared code beside an empty refusal is refused too, since `refused_code` is `''` exactly when `refused` is.\n\nThe code's value is not checked against the documented list: that list lives in `docs/workflows.md` and `scripts/go-module-path.sh`, and a copy in `promote.py` would be a second owner of it.\n\n## Tests\n\nNew cases in `scripts/test_promote.py`:\n\n- `test_a_root_nobody_can_number_plans_its_unnumberable_code`\n- `test_a_root_outside_its_declared_major_plans_its_refusal_code`\n- `test_a_lane_nobody_can_number_plans_its_unnumberable_code`\n- `test_a_lane_outside_its_declared_major_plans_its_refusal_code`\n- `test_a_lane_that_is_not_refused_plans_no_refusal_code`\n- `test_an_unnumberable_lane_carries_its_code_and_one_without_a_code_fails` (subtests: the full pair, no `unnumberable_code`, an empty `unnumberable_code`)\n- `test_a_declared_refusal_and_its_code_must_come_together` (subtests: missing code, empty code, code without a refusal)\n\nEach new case fails against ccb4bd9's `promote.py`: the five plan cases with `KeyError: 'refused_code'`, the unnumberable case in all three subtests (`AttributeError` for the pair, `ModuleUnnumberableError` instead of the missing-code `GhError` for the other two), and the declared-refusal case in all three subtests with `GhError not raised`. The empty-code subtest also fails against an `is None` form of the check, so it pins the empty case and not only the missing one.\n\n`python3 -m unittest test_promote` on this branch: 134 tests, OK.\n\n## Downstream\n\nA downstream consumer of `release_plan` runs its own tests against a checkout of this repository. They pass on this branch and on ccb4bd9 with the same counts: 179 tests each, no failures, no errors.",
          "timestamp": "2026-12-08T23:28:25Z",
          "url": "https://github.com/cplieger/ci/commit/5bdacb51031b9d94c1f4e6294356df468b73a698"
        },
        "date": 1796781440900,
        "tool": "customSmallerIsBetter",
        "benches": [
          {
            "name": "BenchmarkAggregate/join_then_capped - B/op",
            "value": 624,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/join_then_capped - allocs/op",
            "value": 3,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/join_then_capped",
            "value": 1159,
            "range": "± 12.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming - B/op",
            "value": 624,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming - allocs/op",
            "value": 3,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming",
            "value": 1166.5,
            "range": "± 5.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes",
            "value": 4.1045,
            "range": "± 0.0055",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted",
            "value": 10100.5,
            "range": "± 35",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256",
            "value": 638.95,
            "range": "± 2.3",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096",
            "value": 10098.5,
            "range": "± 34.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536",
            "value": 161568.5,
            "range": "± 482",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096",
            "value": 7456,
            "range": "± 102.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096 - B/op",
            "value": 11392,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096 - allocs/op",
            "value": 2,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096",
            "value": 20998,
            "range": "± 159",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096 - B/op",
            "value": 4864,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096 - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096",
            "value": 11535,
            "range": "± 19.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536 - B/op",
            "value": 73728,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536 - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536",
            "value": 182261,
            "range": "± 544.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096 - B/op",
            "value": 4864,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096 - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096",
            "value": 10926.5,
            "range": "± 94.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded - B/op",
            "value": 208,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded",
            "value": 10182.5,
            "range": "± 40.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576 - B/op",
            "value": 368,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576 - allocs/op",
            "value": 4,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576",
            "value": 534,
            "range": "± 3.4",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096 - B/op",
            "value": 368,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096 - allocs/op",
            "value": 4,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096",
            "value": 536.75,
            "range": "± 2.2",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576 - B/op",
            "value": 4046916,
            "range": "± 1.5",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576 - allocs/op",
            "value": 4,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576",
            "value": 5868129,
            "range": "± 109217",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096 - B/op",
            "value": 11456,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096 - allocs/op",
            "value": 3,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096",
            "value": 20763,
            "range": "± 207",
            "unit": "ns/op",
            "extra": "10 samples, median"
          }
        ]
      },
      {
        "commit": {
          "author": {
            "name": "tribble-trouble[bot]",
            "username": "tribble-trouble[bot]",
            "email": "338123824+tribble-trouble[bot]@users.noreply.github.com"
          },
          "committer": {
            "name": "GitHub",
            "username": "web-flow",
            "email": "noreply@github.com"
          },
          "id": "aebef74d1b9efb2a3faa02a646f97b89ee5f2baa",
          "message": "chore(deps): update cplieger/ci digest to 4984b45 (#1488)\n\nCo-authored-by: tribble-trouble[bot] <338123824+tribble-trouble[bot]@users.noreply.github.com>",
          "timestamp": "2026-12-16T00:15:44Z",
          "url": "https://github.com/cplieger/ci/commit/aebef74d1b9efb2a3faa02a646f97b89ee5f2baa"
        },
        "date": 1797386870491,
        "tool": "customSmallerIsBetter",
        "benches": [
          {
            "name": "BenchmarkAggregate/join_then_capped - B/op",
            "value": 624,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/join_then_capped - allocs/op",
            "value": 3,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/join_then_capped",
            "value": 1124,
            "range": "± 5.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming - B/op",
            "value": 624,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming - allocs/op",
            "value": 3,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkAggregate/streaming",
            "value": 1134.5,
            "range": "± 7",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkCapBytes",
            "value": 4.107,
            "range": "± 0.017",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkNewUntrusted",
            "value": 10143.5,
            "range": "± 556",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_256",
            "value": 639.25,
            "range": "± 1.3",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_4096",
            "value": 10113,
            "range": "± 133",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_ascii/bytes_65536",
            "value": 161449,
            "range": "± 264.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096 - B/op",
            "value": 0,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096 - allocs/op",
            "value": 0,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/clean_utf8/bytes_4096",
            "value": 7572.5,
            "range": "± 201.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096 - B/op",
            "value": 11392,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096 - allocs/op",
            "value": 2,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/invalid_utf8/bytes_4096",
            "value": 20998,
            "range": "± 67.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096 - B/op",
            "value": 4864,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096 - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_4096",
            "value": 11478.5,
            "range": "± 56",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536 - B/op",
            "value": 73728,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536 - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_dense/bytes_65536",
            "value": 182654.5,
            "range": "± 151",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096 - B/op",
            "value": 4864,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096 - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitize/unsafe_tail/bytes_4096",
            "value": 10598,
            "range": "± 67",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded - B/op",
            "value": 208,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded - allocs/op",
            "value": 1,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkSanitizeSingleLineBounded",
            "value": 10172,
            "range": "± 30.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576 - B/op",
            "value": 368,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576 - allocs/op",
            "value": 4,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_1048576",
            "value": 543.2,
            "range": "± 1.75",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096 - B/op",
            "value": 368,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096 - allocs/op",
            "value": 4,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/cap_first/bytes_4096",
            "value": 533.95,
            "range": "± 2.55",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576 - B/op",
            "value": 4046915.5,
            "range": "± 2",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576 - allocs/op",
            "value": 4,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_1048576",
            "value": 5676719.5,
            "range": "± 85239",
            "unit": "ns/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096 - B/op",
            "value": 11456,
            "range": "± 0",
            "unit": "B/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096 - allocs/op",
            "value": 3,
            "range": "± 0",
            "unit": "allocs/op",
            "extra": "10 samples, median"
          },
          {
            "name": "BenchmarkWorkBound/sanitize_first/bytes_4096",
            "value": 20865.5,
            "range": "± 257.5",
            "unit": "ns/op",
            "extra": "10 samples, median"
          }
        ]
      }
    ]
  }
}