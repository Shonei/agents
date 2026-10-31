package rag

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/Shonei/agents/cmd/rag/index"
	"github.com/Shonei/agents/pkg/config"
	"github.com/Shonei/agents/pkg/sdk/gemini"
	"github.com/Shonei/agents/pkg/storage"
	"github.com/Shonei/agents/pkg/utils"
)

type indexCommand struct {
	configFactory *config.ConfigFactory
	dirPath       string
	file          string
	strategy      string
}

// NewIndexCommand implements the `agents rag index` command.
func NewIndexCommand(c *config.ConfigFactory) *cobra.Command {
	r := &indexCommand{
		configFactory: c,
	}

	cmd := &cobra.Command{
		Use:   "index",
		Short: "Index a folder into the local RAG store",
		Run:   r.RunIndex,
	}

	flags := cmd.Flags()

	flags.StringVar(&r.dirPath, "dir", "", "Path to the directory to index. Files in a .gitignore file will be ignored. If both --dir and --file are set an error will be returned.")
	flags.StringVar(&r.file, "file", "", "Path to a specific file to index. If both --dir and --file are set an error will be returned.")
	flags.StringVar(&r.strategy, "strategy", "", "Indexing strategy to use. Defaults to 'none'. Available strategies: 'none', 'summary', 'go'.")

	cmd.AddCommand(NewSummaryCommand(c))

	return cmd
}

func (r *indexCommand) RunIndex(cmd *cobra.Command, args []string) {
	r.configFactory.LoadConfig()

	if r.dirPath != "" && r.file != "" {
		utils.NewExitError().WithMessage("both --dir and --file were set. Please choose one or the other.").Done()
	}

	if r.dirPath != "" {
		r.indexDir()

		return
	}

	if r.file != "" {
		r.indexFile()

		return
	}

	// Default to current directory if no path provided
	r.dirPath = "."
	r.indexDir()
}

func (r *indexCommand) indexFile() {
	if !filepath.IsAbs(r.file) {
		cwd, err := os.Getwd()
		if err != nil {
			utils.NewExitError().WithMessage("failed to get current directory").WithReason(err).Done()
		}

		r.file = filepath.Join(cwd, r.file)
	}
	r.file = filepath.Clean(r.file)

	storeName := filepath.Dir(r.file)

	store := r.configFactory.GetDB()
	geminiKey := r.configFactory.GetGeminiAPIKey()
	g := gemini.NewAgent(
		gemini.WithAPIKey(geminiKey),
		gemini.WithEmbeddingDim(storage.SearchVectorSize),
	)

	isBin, err := utils.IsBinaryFile(r.file)
	if err != nil {
		utils.NewExitError().WithMessage("failed to inspect file").WithReason(err).Done()
	}

	if isBin {
		utils.NewExitError().WithMessage(fmt.Sprintf("refusing to index binary file %s", r.file)).Done()
	}

	contentBytes, err := os.ReadFile(r.file)
	if err != nil {
		utils.NewExitError().WithMessage("failed to read file").WithReason(err).Done()
	}

	strategy, err := r.getStrategy()
	if err != nil {
		utils.NewExitError().WithMessage("failed to get strategy").WithReason(err).Done()
	}

	fileObj := utils.File{
		Path:    r.file,
		Content: string(contentBytes),
	}

	chunks, err := strategy(fileObj.Path, fileObj.Content)
	if err != nil {
		utils.NewExitError().WithMessage("failed to chunk content").WithReason(err).Done()
	}

	if err := r.indexChunks(store, g, fileObj, chunks, storeName); err != nil {
		utils.NewExitError().WithMessage("failed to store document").WithReason(err).Done()
	}
}

func (r *indexCommand) indexDir() {
	if !filepath.IsAbs(r.dirPath) {
		cwd, err := os.Getwd()
		if err != nil {
			utils.NewExitError().WithMessage("failed to get current directory").WithReason(err).Done()
		}

		r.dirPath = filepath.Join(cwd, r.dirPath)
	}
	r.dirPath = filepath.Clean(r.dirPath)

	storeName := r.dirPath
	store := r.configFactory.GetDB()

	files, err := utils.CollectFiles(r.dirPath, false)
	if err != nil {
		utils.NewExitError().WithMessage("failed to collect files").WithReason(err).Done()
	}

	geminiKey := r.configFactory.GetGeminiAPIKey()

	g := gemini.NewAgent(
		gemini.WithAPIKey(geminiKey),
		gemini.WithEmbeddingDim(storage.SearchVectorSize),
	)

	strategy, err := r.getStrategy()
	if err != nil {
		utils.NewExitError().WithMessage("failed to get strategy").WithReason(err).Done()
	}

	for _, file := range files {
		// check if file is already indexed
		metaSearch, err := store.MetaSearch(map[string]string{
			"path": file.Path,
		}, storeName)
		if err != nil {
			utils.NewExitError().WithMessage("failed to search meta").WithReason(err).Done()
		}

		if len(metaSearch) > 0 {
			fmt.Printf("File %s already indexed\n", file.Path)

			continue
		}

		chunks, err := strategy(file.Path, file.Content)
		if err != nil {
			fmt.Fprintf(os.Stderr, "skipping %s: failed to chunk content: %v\n", file.Path, err)

			continue
		}

		fmt.Printf("Indexing file %s\n", file.Path)

		if err := r.indexChunks(store, g, file, chunks, storeName); err != nil {
			fmt.Fprintf(os.Stderr, "skipping %s: %v\n", file.Path, err)

			continue
		}
	}
}

func (r *indexCommand) indexChunks(
	store *storage.Storage,
	g *gemini.Agent,
	file utils.File,
	chunks []index.Chunk,
	storeName string,
) error {
	for i, chunk := range chunks {
		title := filepath.Base(file.Path)
		if sym := chunk.Meta["symbol_name"]; sym != "" {
			title = fmt.Sprintf("%s - %s", title, sym)
		}

		vec, err := g.Embedding(
			chunk.Content,
			gemini.WithTaskType(gemini.TaskTypeRetrievalDocument),
			gemini.WithTitle(title),
		)
		if err != nil {
			return fmt.Errorf("failed to create embedding: %w", err)
		}

		fileMeta := map[string]string{
			"path":         file.Path,
			"indexed_at":   time.Now().Format(time.RFC3339),
			"size":         fmt.Sprintf("%d", len(file.Content)),
			"ext":          filepath.Ext(file.Path),
			"chunk":        fmt.Sprintf("%d", i),
			"total_chunks": fmt.Sprintf("%d", len(chunks)),
			"strategy":     r.strategy,
		}

		for k, v := range chunk.Meta {
			fileMeta[k] = v
		}

		doc := &storage.Document{
			Content: chunk.Content,
			Meta:    fileMeta,
			Store:   storeName,
			Vec:     vec,
		}

		if err := store.AddDocument(doc); err != nil {
			return fmt.Errorf("failed to store document: %w", err)
		}
	}

	return nil
}

func (r *indexCommand) getStrategy() (index.Strategy, error) {
	if r.strategy == "" || r.strategy == "none" {
		return func(path string, s string) ([]index.Chunk, error) {
			return []index.Chunk{{Content: s, Meta: map[string]string{}}}, nil
		}, nil
	}

	if r.strategy == "summary" {
		strats, err := index.NewSummaryStrategy(r.configFactory)
		if err != nil {
			return nil, fmt.Errorf("failed to create summary strategy: %w", err)
		}

		return strats.Summarize, nil
	}

	if r.strategy == "go" {
		strats := index.NewGoStrategy()

		return strats.Chunk, nil
	}

	return nil, fmt.Errorf("unknown strategy: %s", r.strategy)
}
