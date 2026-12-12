#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""统计模型面人工金标准规模，生成 stats.json。只读 index.json，不改真值。"""

import json
import os
from collections import Counter

HERE = os.path.dirname(os.path.abspath(__file__))


def main():
    with open(os.path.join(HERE, "index.json"), encoding="utf-8") as f:
        data = json.load(f)
    merge = data["merge_samples"]
    suff = data["sufficiency_samples"]
    allc = merge + suff
    total = len(allc)
    negatives = sum(1 for c in allc if c["is_negative"])
    stats = {
        "schema_version": "1.0",
        "source": "tests/gold/model/index.json（人工显式标注）",
        "total": total,
        "merge_sample_count": len(merge),
        "sufficiency_sample_count": len(suff),
        "negative_count": negatives,
        "negative_ratio": round(negatives / total, 4) if total else 0,
        "by_group": dict(sorted(Counter(c["group"] for c in allc).items())),
        "by_rule": dict(sorted(Counter(c["rule"] for c in allc).items())),
        "annotation_source_coverage": sum(1 for c in allc if c.get("source")) == total,
        "acceptance_definition": "采纳率 = 人工确认后被采纳结论数 ÷ 模型产出结论数",
        "thresholds": {
            "min_merge_samples": 30,
            "min_sufficiency_samples": 30,
            "min_negative_ratio": 0.50,
        },
        "checks": {
            "merge_count_ok": len(merge) >= 30,
            "sufficiency_count_ok": len(suff) >= 30,
            "negative_ratio_ok": negatives / total >= 0.50 if total else False,
            "source_field_ok": sum(1 for c in allc if c.get("source")) == total,
        },
    }
    out = os.path.join(HERE, "stats.json")
    with open(out, "w", encoding="utf-8") as f:
        json.dump(stats, f, ensure_ascii=False, indent=2)
        f.write("\n")
    print("缺陷归并=%d 证据充分性=%d 总数=%d 负样本=%d (%.2f%%)" % (
        len(merge), len(suff), total, negatives, stats["negative_ratio"] * 100))
    print("统计已写入", out)
    return 0 if all(stats["checks"].values()) else 1


if __name__ == "__main__":
    raise SystemExit(main())
