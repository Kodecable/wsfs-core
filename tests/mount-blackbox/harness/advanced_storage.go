package harness

type advancedStorage interface {
	Prepare() error
	CaseDir(name string) (string, error)
	Close(preserve bool) error
	ArtifactDir() string
}
