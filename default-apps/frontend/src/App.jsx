const highlights = [
  'Deploy estático em bucket S3-compatible',
  'Frontend isolado das aplicações containerizadas',
  'Contrato pronto para SeaweedFS',
]

export default function App() {
  return (
    <main className="shell">
      <section className="hero">
        <p className="eyebrow">Cloud Labs</p>
        <h1>Default Frontend</h1>
        <p className="lead">
          Um ponto de partida simples em React para validar o fluxo de deploy
          estático com artefatos publicados em um object store compatível com S3.
        </p>
        <div className="actions">
          <a className="button primary" href="https://react.dev" target="_blank" rel="noreferrer">
            React Docs
          </a>
          <a className="button secondary" href="https://seaweedfs.com" target="_blank" rel="noreferrer">
            SeaweedFS
          </a>
        </div>
      </section>

      <section className="panel">
        <h2>O que este app valida</h2>
        <ul>
          {highlights.map((item) => (
            <li key={item}>{item}</li>
          ))}
        </ul>
      </section>
    </main>
  )
}
