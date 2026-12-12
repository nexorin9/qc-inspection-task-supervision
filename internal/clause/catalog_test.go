package clause

import (
	"testing"

	"qc-inspection-task-supervision/internal/model"
)

func TestLoadAndVersions(t *testing.T) {
	cat, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Clauses) < 60 {
		t.Fatalf("条款覆盖不足：%d", len(cat.Clauses))
	}
	systems := cat.Systems()
	if len(systems) != 18 {
		t.Fatalf("覆盖制度数=%d，应为 18", len(systems))
	}
	versions := RegisteredVersions()
	if len(versions) < 3 {
		t.Fatalf("已登记版本不足：%v", versions)
	}
	for i := 1; i < len(versions); i++ {
		if versions[i-1] >= versions[i] {
			t.Errorf("catalog_version 未升序：%s >= %s", versions[i-1], versions[i])
		}
	}
	for _, v := range versions {
		c, err := LoadVersion(v)
		if err != nil {
			t.Errorf("LoadVersion(%s)：%v", v, err)
			continue
		}
		if c.CatalogVersion() != v {
			t.Errorf("LoadVersion(%s) 返回 %s", v, c.CatalogVersion())
		}
	}
	if _, err := LoadVersion("CS9999.9"); err == nil {
		t.Error("未登记版本应拒绝装载")
	}
}

func TestVersionCompareAndRefusal(t *testing.T) {
	cases := []struct {
		bound, current string
		want           VersionRelation
	}{
		{"CS2021.1", "CS2024.1", VersionBehind},
		{"CS2022.1", "CS2024.1", VersionBehind},
		{"CS2024.1", "CS2024.1", VersionSame},
		{"CS2025.1", "CS2024.1", VersionAhead},
	}
	for _, tc := range cases {
		if got := VersionCompare(tc.bound, tc.current); got != tc.want {
			t.Errorf("VersionCompare(%s,%s)=%s，want %s", tc.bound, tc.current, got, tc.want)
		}
	}
	cat, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	checks := []struct {
		version string
		code    string
	}{
		{"", ReasonCatalogVersionMissing},
		{"CS2021.1", ReasonCatalogVersionBehind},
		{"CS2025.1", ReasonCatalogVersionAhead},
	}
	for _, tc := range checks {
		got := cat.CheckVersion(model.InspectionTask{TaskID: "T1", CatalogVersion: tc.version})
		if got.Passed || got.ReasonCode != tc.code {
			t.Errorf("版本 %q：%+v，want code=%s", tc.version, got, tc.code)
		}
	}
	if got := cat.CheckVersion(model.InspectionTask{TaskID: "T1", CatalogVersion: cat.Version}); !got.Passed {
		t.Errorf("一致口径应放行：%+v", got)
	}
}

func TestUnregisteredMarker(t *testing.T) {
	cat, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	bad := cat.ValidateItem(model.CheckItem{Code: "I1", ClauseRef: "CS18-99-9", ClauseText: "任意"})
	if bad.Passed || !bad.Unregistered || bad.ReasonCode != ReasonClauseNotRegistered {
		t.Errorf("未登记条款应拒并打标记：%+v", bad)
	}
	cl, ok := cat.Lookup("CS18-15-1")
	if !ok {
		t.Fatal("CS18-15-1 应存在")
	}
	good := cat.ValidateItem(model.CheckItem{Code: "I2", ClauseRef: cl.ClauseRef, ClauseText: cl.ClauseText})
	if !good.Passed || good.Unregistered {
		t.Errorf("已登记条款应通过：%+v", good)
	}
}
