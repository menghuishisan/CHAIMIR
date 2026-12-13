// 读取成绩发布范围。
package grade

import "context"

// ListGradePublications 读取 M11 最新锁事件关联的课程发布范围。
func (t *txStore) ListGradePublications(ctx context.Context) ([]gradePublication, error) {
	rows, err := t.q.ListGradePublications(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]gradePublication, 0, len(rows))
	for _, row := range rows {
		out = append(out, gradePublication{CourseID: row.CourseID, SemesterID: row.SemesterID, Published: row.Published})
	}
	return out, nil
}
