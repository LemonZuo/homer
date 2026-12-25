package db

import (
	"fmt"
	"slices"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// EnsureSchema 启动时的表结构兜底：只补缺失的表、列、索引，不改动已有的列。
//
// 不用 GORM 的 AutoMigrate：它发现列定义与模型 tag 不一致就会 MODIFY，把 sql/ 脚本声明的
// NOT NULL、默认值、ON UPDATE 抹掉，还会按自己的命名重复建索引。列定义变更一律走 sql/ 增量脚本。
func EnsureSchema(gdb *gorm.DB, models ...any) error {
	for _, m := range models {
		if err := ensureTable(gdb, m); err != nil {
			return fmt.Errorf("%T: %w", m, err)
		}
	}
	return nil
}

func ensureTable(gdb *gorm.DB, value any) error {
	migrator := gdb.Migrator()
	if !migrator.HasTable(value) {
		return migrator.CreateTable(value)
	}
	stmt := &gorm.Statement{DB: gdb}
	if err := stmt.Parse(value); err != nil {
		return err
	}

	columns, err := migrator.ColumnTypes(value)
	if err != nil {
		return err
	}
	for _, name := range stmt.Schema.DBNames {
		if slices.ContainsFunc(columns, func(c gorm.ColumnType) bool { return c.Name() == name }) {
			continue
		}
		if err := migrator.AddColumn(value, name); err != nil {
			return err
		}
	}

	indexes, err := migrator.GetIndexes(value)
	if err != nil {
		return err
	}
	for _, want := range stmt.Schema.ParseIndexes() {
		if indexCovered(want, indexes) {
			continue
		}
		if err := migrator.CreateIndex(value, want.Name); err != nil {
			return err
		}
	}
	return nil
}

// indexCovered 判断模型声明的索引是否已由现有索引满足（sql/ 脚本与 GORM 的索引命名不同，不能只比名字）：
// 唯一索引要求列完全一致；普通索引是现有索引的最左前缀即可。
func indexCovered(want *schema.Index, existing []gorm.Index) bool {
	columns := make([]string, len(want.Fields))
	for i, f := range want.Fields {
		columns[i] = f.DBName
	}
	for _, idx := range existing {
		if idx.Name() == want.Name {
			return true
		}
		have := idx.Columns()
		if want.Class == "UNIQUE" {
			if unique, _ := idx.Unique(); unique && slices.Equal(have, columns) {
				return true
			}
			continue
		}
		if len(have) >= len(columns) && slices.Equal(have[:len(columns)], columns) {
			return true
		}
	}
	return false
}
