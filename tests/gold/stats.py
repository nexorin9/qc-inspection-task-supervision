#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""统计规则面人工金标准的规模与分类分布，生成 stats.json。

只读 index.json，不调用产品代码，不修改任何人工标注真值。
用法：cd tests/gold && python3 stats.py
"""

import json
import os
from collections import Counter

HERE = os.path.dirname(os.path.abspath(__file__))


def main():
    with open(os.path.join(HERE, "index.json"), encoding="utf-8") as f:
        data = json.load(f)
    seqs = data["sequences"]
    evts = data["single_events"]
    all_cases = seqs + evts
    total = len(all_cases)
    negatives = sum(1 for c in all_cases if c["is_negative"])
    abstain = sum(1 for c in all_cases if c["expected_verdict"] == "拒判")
    unhandled = sum(1 for c in all_cases if c["expected_verdict"] == "不可处理")
    disagreements = sum(1 for c in all_cases if c["agreement"].startswith("两人独立标注分歧"))

    stats = {
        "schema_version": "1.0",
        "source": "tests/gold/index.json（人工显式标注）",
        "total": total,
        "sequence_count": len(seqs),
        "single_event_count": len(evts),
        "negative_count": negatives,
        "negative_ratio": round(negatives / total, 4) if total else 0,
        "abstain_count": abstain,
        "abstain_ratio": round(abstain / total, 4) if total else 0,
        "unhandled_count": unhandled,
        "disagreement_count": disagreements,
        "by_kind": {
            "sequence": {
                "total": len(seqs),
                "negative": sum(1 for c in seqs if c["is_negative"]),
            },
            "single_event": {
                "total": len(evts),
                "negative": sum(1 for c in evts if c["is_negative"]),
            },
        },
        "by_rule": dict(sorted(Counter(c["rule"] for c in all_cases).items())),
        "by_group": dict(sorted(Counter(c["group"] for c in all_cases).items())),
        "by_expected_verdict": dict(sorted(Counter(c["expected_verdict"] for c in all_cases).items())),
        "thresholds": {
            "min_sequences": 50,
            "min_single_events": 60,
            "min_negative_ratio": 0.50,
            "max_abstain_ratio": 0.05,
        },
        "checks": {
            "sequence_count_ok": len(seqs) >= 50,
            "single_event_count_ok": len(evts) >= 60,
            "negative_ratio_ok": negatives / total >= 0.50 if total else False,
            "abstain_ratio_ok": abstain / total <= 0.05 if total else False,
        },
    }
    out = os.path.join(HERE, "stats.json")
    with open(out, "w", encoding="utf-8") as f:
        json.dump(stats, f, ensure_ascii=False, indent=2)
        f.write("\n")
    print("样本总数=%d 负样本=%d (%.2f%%) 序列=%d 单事件=%d 拒判=%d" % (
        total, negatives, stats["negative_ratio"] * 100, len(seqs), len(evts), abstain))
    print("统计已写入", out)
    return 0 if all(stats["checks"].values()) else 1


if __name__ == "__main__":
    raise SystemExit(main())
