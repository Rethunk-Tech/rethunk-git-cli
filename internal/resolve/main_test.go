package resolve

import (
	"os"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/lsptest"
)

func TestMain(m *testing.M) { os.Exit(lsptest.RunWithoutManagedDaemon(m)) }
