ALTER TABLE projects ADD COLUMN project_uid INTEGER;
ALTER TABLE projects ADD COLUMN project_gid INTEGER;

CREATE UNIQUE INDEX projects_project_uid
ON projects(project_uid)
WHERE project_uid IS NOT NULL;
